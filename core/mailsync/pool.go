package mailsync

import (
	"context"
	"sync"
	"time"
)

// Pool keeps one idle connection per account so repeated operations (sync
// passes, marking mail read) reuse a logged-in session instead of paying
// for a TLS handshake and a login every time. An idle connection is checked
// with NOOP before reuse and dropped when it has been idle for longer than
// its TTL (servers close idle sessions themselves, iCloud after ~30 minutes).
type Pool struct {
	mu    sync.Mutex
	idle  map[int64]*idleConn
	held  map[int64]int
	ttl   time.Duration
	now   func() time.Time
	dials int // total connections opened (for tests and diagnostics)
}

type idleConn struct {
	conn  Conn
	since time.Time
}

// NewPool creates a pool. Idle connections older than ttl are discarded.
func NewPool(ttl time.Duration) *Pool {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	return &Pool{idle: make(map[int64]*idleConn), held: make(map[int64]int), ttl: ttl, now: time.Now}
}

// IdleTTL is how long an unused connection is kept before it is dropped.
func (p *Pool) IdleTTL() time.Duration { return p.ttl }

// Dials reports how many connections the pool has opened.
func (p *Pool) Dials() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dials
}

// Acquire returns a live, logged-in connection for the account. It reuses
// the account's idle connection when NOOP confirms it is still open, and
// otherwise dials a new one with dial.
func (p *Pool) Acquire(ctx context.Context, accountID int64, dial func(ctx context.Context) (Conn, error)) (Conn, error) {
	if c := p.takeIdle(accountID); c != nil {
		nctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := c.Noop(nctx)
		cancel()
		if err == nil {
			p.mu.Lock()
			p.held[accountID]++
			p.mu.Unlock()
			return c, nil
		}
		_ = c.Close()
	}
	c, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.dials++
	p.held[accountID]++
	p.mu.Unlock()
	return c, nil
}

// Release returns a connection to the pool when reusable is true and the
// account has no idle connection yet; otherwise it is closed.
func (p *Pool) Release(accountID int64, c Conn, reusable bool) {
	if c == nil {
		return
	}
	p.mu.Lock()
	p.held[accountID]--
	if reusable && p.held[accountID] >= 0 && p.idle[accountID] == nil {
		p.idle[accountID] = &idleConn{conn: c, since: p.now()}
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	_ = c.Close()
}

func (p *Pool) takeIdle(accountID int64) Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	ic := p.idle[accountID]
	if ic == nil {
		return nil
	}
	delete(p.idle, accountID)
	if p.now().Sub(ic.since) > p.ttl {
		_ = ic.conn.Close()
		return nil
	}
	return ic.conn
}

// CloseIdle closes idle connections that have been idle for longer than
// olderThan and returns how many were closed.
func (p *Pool) CloseIdle(olderThan time.Duration) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for id, ic := range p.idle {
		if p.now().Sub(ic.since) >= olderThan {
			_ = ic.conn.Close()
			delete(p.idle, id)
			n++
		}
	}
	return n
}

// Forget drops the account's idle connection (the account was deleted or
// its credentials changed).
func (p *Pool) Forget(accountID int64) {
	p.mu.Lock()
	ic := p.idle[accountID]
	delete(p.idle, accountID)
	p.mu.Unlock()
	if ic != nil {
		_ = ic.conn.Close()
	}
}

// Close closes every idle connection. Called at shutdown.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, ic := range p.idle {
		_ = ic.conn.Close()
		delete(p.idle, id)
	}
}

// With runs fn with a connection for the account and returns it to the pool
// afterwards (unless fn failed, in which case the connection is dropped).
func (p *Pool) With(ctx context.Context, accountID int64, dial func(ctx context.Context) (Conn, error), fn func(Conn) error) error {
	c, err := p.Acquire(ctx, accountID, dial)
	if err != nil {
		return err
	}
	err = fn(c)
	p.Release(accountID, c, err == nil)
	return err
}
