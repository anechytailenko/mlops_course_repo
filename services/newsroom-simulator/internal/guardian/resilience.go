package guardian

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// TransientError is a failure that may pass on its own: no response, HTTP 5xx or a per-minute 429.
// RetryAfter is the server's wait hint, or 0 when it gave none.
type TransientError struct {
	Msg        string
	RetryAfter time.Duration
}

// Error returns the message, which names no URL and no key.
func (e *TransientError) Error() string {
	return e.Msg
}

// Sleeper waits d or until ctx ends; a fake in tests records the waits instead.
type Sleeper func(ctx context.Context, d time.Duration) error

// Sleep is the real Sleeper.
func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Retry calls a function again after a *TransientError, at most Attempts calls in total (decorator
// pattern). It waits Base * 2^n between calls, or the server's RetryAfter, never longer than Max. Any
// other error returns at once: retrying a wrong key or a used-up quota only burns calls.
type Retry struct {
	Attempts int
	Base     time.Duration
	Max      time.Duration
	Sleep    Sleeper
}

// DefaultRetry is 4 attempts with waits of 1, 2 and 4 s, capped at 60 s.
func DefaultRetry() Retry {
	return Retry{Attempts: 4, Base: time.Second, Max: time.Minute, Sleep: Sleep}
}

// Do calls fn until it succeeds, fails with a non-transient error, or the attempts run out; the
// last error is returned.
func (r Retry) Do(ctx context.Context, fn func() error) error {
	if r.Attempts < 1 {
		return errors.New("retry: attempts must be at least 1")
	}
	var err error
	for attempt := 1; ; attempt++ {
		err = fn()
		var transient *TransientError
		if err == nil || !errors.As(err, &transient) || attempt == r.Attempts {
			return err
		}
		if err := r.Sleep(ctx, r.delay(attempt, transient.RetryAfter)); err != nil {
			return err
		}
	}
}

// delay returns the wait before retry number attempt (from 1): the hint if given, else exponential.
func (r Retry) delay(attempt int, hint time.Duration) time.Duration {
	wait := hint
	if wait <= 0 {
		wait = r.Base << (attempt - 1)
	}
	return min(wait, r.Max)
}

// RateLimit allows at most Calls call starts in any window of Period (sliding window). A call over
// the limit waits until the oldest start leaves the window instead of failing. One RateLimit holds
// the window, so every call through it shares the budget, retries included.
type RateLimit struct {
	calls  int
	period time.Duration
	clock  func() time.Time
	sleep  Sleeper
	mu     sync.Mutex
	starts []time.Time
}

// NewRateLimit returns a limit of calls per period with the given clock and sleeper (fakes in tests).
func NewRateLimit(calls int, period time.Duration, clock func() time.Time, sleep Sleeper) (*RateLimit, error) {
	if calls < 1 || period <= 0 {
		return nil, fmt.Errorf("rate limit: calls must be at least 1 and period positive")
	}
	return &RateLimit{calls: calls, period: period, clock: clock, sleep: sleep}, nil
}

// DefaultRateLimit is the Guardian limit of 60 calls per minute.
func DefaultRateLimit() *RateLimit {
	limit, _ := NewRateLimit(60, time.Minute, time.Now, Sleep)
	return limit
}

// Wait takes a slot in the window, sleeping first when the window is full. After the sleep it drops
// the oldest start without comparing clocks again, so clock rounding cannot make it loop.
func (l *RateLimit) Wait(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	for len(l.starts) > 0 && now.Sub(l.starts[0]) >= l.period {
		l.starts = l.starts[1:]
	}
	if len(l.starts) >= l.calls {
		wait := l.period - now.Sub(l.starts[0])
		l.starts = l.starts[1:]
		if err := l.sleep(ctx, wait); err != nil {
			return err
		}
		now = later(l.clock(), now.Add(wait))
	}
	l.starts = append(l.starts, now)
	return nil
}

// later returns the later of two times.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
