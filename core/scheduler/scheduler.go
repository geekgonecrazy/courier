// Package scheduler runs periodic background jobs, one per account, such as
// syncing mail and calendars.
//
// A job sleeps between runs for as long as its Run function asks (the poll
// interval, or less when there is background work to continue). Jobs can be
// triggered to run immediately, optionally waiting for that pass to finish,
// which is what the "sync now" API uses so callers see fresh data.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// ErrTimeout is returned by Trigger when the run did not finish in time.
var ErrTimeout = errors.New("timed out waiting for the job to finish")

// Run performs one pass for an account and returns how long to wait before
// the next one. A non-positive delay stops the job (the account is gone or
// disabled).
type Run func(ctx context.Context, id int64) (next time.Duration)

// Scheduler keeps one goroutine per job.
type Scheduler struct {
	run    Run
	minGap time.Duration
	logger *slog.Logger

	mu     sync.Mutex
	ctx    context.Context
	jobs   map[int64]*job
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type job struct {
	wake  chan struct{}
	mu    sync.Mutex
	done  chan struct{} // closed when the current or next run finishes
	timer *time.Timer
}

// New creates a scheduler. minGap is the smallest delay between two runs.
func New(run Run, logger *slog.Logger, minGap time.Duration) *Scheduler {
	if minGap <= 0 {
		minGap = time.Second
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Scheduler{run: run, minGap: minGap, logger: logger, jobs: map[int64]*job{}}
}

// Start begins running jobs. Ensure does nothing before Start.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.cancel = context.WithCancel(ctx)
}

// Stop cancels every job and waits for in-flight runs to return.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// Ensure starts a job for the account if it isn't running yet. The first
// run happens after initialDelay (zero: right away).
func (s *Scheduler) Ensure(id int64, initialDelay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return
	}
	if _, ok := s.jobs[id]; ok {
		return
	}
	j := &job{wake: make(chan struct{}, 1), done: make(chan struct{})}
	j.timer = time.NewTimer(initialDelay)
	s.jobs[id] = j
	s.wg.Add(1)
	go s.loop(s.ctx, id, j)
}

// Remove stops a job (the account was deleted or disabled) and waits for an
// in-flight run to return.
func (s *Scheduler) Remove(id int64) {
	s.mu.Lock()
	j, ok := s.jobs[id]
	if ok {
		delete(s.jobs, id)
	}
	s.mu.Unlock()
	if ok {
		j.mu.Lock()
		j.timer.Stop()
		j.mu.Unlock()
	}
}

// Trigger wakes a job and, when wait is positive, blocks until a run
// completes or the wait expires. It returns ErrTimeout in the latter case;
// the run still proceeds in the background.
func (s *Scheduler) Trigger(ctx context.Context, id int64, wait time.Duration) error {
	s.mu.Lock()
	j, ok := s.jobs[id]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	j.mu.Lock()
	done := j.done
	j.mu.Unlock()
	select {
	case j.wake <- struct{}{}:
	default:
		// Already waking.
	}
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		return ErrTimeout
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scheduler) loop(ctx context.Context, id int64, j *job) {
	defer s.wg.Done()
	defer func() {
		j.mu.Lock()
		j.timer.Stop()
		j.mu.Unlock()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-j.wake:
		case <-j.timer.C:
		}
		next := s.run(ctx, id)
		if next <= 0 {
			// The job is finished: forget it.
			s.mu.Lock()
			if s.jobs[id] == j {
				delete(s.jobs, id)
			}
			s.mu.Unlock()
			return
		}
		if next < s.minGap {
			next = s.minGap
		}
		j.mu.Lock()
		close(j.done)
		j.done = make(chan struct{})
		j.timer.Reset(next)
		j.mu.Unlock()
	}
}
