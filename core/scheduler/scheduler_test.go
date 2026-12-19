package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerRunsAndTriggers(t *testing.T) {
	var runs atomic.Int32
	ran := make(chan struct{}, 10)
	s := New(func(ctx context.Context, id int64) time.Duration {
		runs.Add(1)
		ran <- struct{}{}
		return time.Hour
	}, nil, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	defer s.Stop()

	s.Ensure(1, 0)
	<-ran
	if runs.Load() != 1 {
		t.Fatalf("runs = %d", runs.Load())
	}

	// A trigger runs the job immediately and waits for it.
	if err := s.Trigger(ctx, 1, time.Second); err != nil {
		t.Fatal(err)
	}
	<-ran
	if runs.Load() != 2 {
		t.Fatalf("runs after trigger = %d", runs.Load())
	}

	// Jobs are independent and Ensure is idempotent.
	s.Ensure(2, 0)
	s.Ensure(2, time.Hour)
	<-ran
	if runs.Load() != 3 {
		t.Fatalf("runs = %d, want 3", runs.Load())
	}

	// A job that asks to stop is forgotten.
	s.Remove(1)
	if err := s.Trigger(ctx, 1, time.Second); err != nil {
		t.Fatalf("trigger on removed job: %v", err)
	}
}

func TestSchedulerStopsJobOnNonPositiveDelay(t *testing.T) {
	ran := make(chan struct{}, 10)
	s := New(func(ctx context.Context, id int64) time.Duration {
		ran <- struct{}{}
		return 0
	}, nil, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	defer s.Stop()

	s.Ensure(7, 0)
	<-ran
	time.Sleep(10 * time.Millisecond)
	s.mu.Lock()
	_, exists := s.jobs[7]
	s.mu.Unlock()
	if exists {
		t.Fatal("finished job still tracked")
	}
}

func TestTriggerTimesOut(t *testing.T) {
	started := make(chan struct{}, 10)
	release := make(chan struct{})
	s := New(func(ctx context.Context, id int64) time.Duration {
		started <- struct{}{}
		<-release
		return time.Hour
	}, nil, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	defer s.Stop()
	s.Ensure(1, 0)
	<-started
	if err := s.Trigger(ctx, 1, 20*time.Millisecond); err != ErrTimeout {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	close(release)
}
