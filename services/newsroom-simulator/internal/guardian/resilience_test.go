package guardian

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// recorder is a Sleeper that records the waits and, when clock is set, moves it forward.
type recorder struct {
	waits []time.Duration
	clock *time.Time
}

// sleep records d and advances the fake clock.
func (r *recorder) sleep(_ context.Context, d time.Duration) error {
	r.waits = append(r.waits, d)
	if r.clock != nil {
		*r.clock = r.clock.Add(d)
	}
	return nil
}

// flaky returns a function that fails transiently n times, then succeeds, and counts its calls.
func flaky(n int, hint time.Duration) (func() error, *int) {
	calls := 0
	return func() error {
		calls++
		if calls <= n {
			return &TransientError{Msg: "502", RetryAfter: hint}
		}
		return nil
	}, &calls
}

// TestRetryBacksOffExponentially: two transient failures, then success: three calls, waits 1 s and 2 s.
func TestRetryBacksOffExponentially(t *testing.T) {
	rec := &recorder{}
	fn, calls := flaky(2, 0)
	r := Retry{Attempts: 4, Base: time.Second, Max: time.Minute, Sleep: rec.sleep}
	if err := r.Do(context.Background(), fn); err != nil || *calls != 3 || !slices.Equal(rec.waits, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("err %v calls %d waits %v", err, *calls, rec.waits)
	}
}

// TestRetryGivesUpAndPassesOtherErrorsAtOnce: with 3 attempts the third failure is returned after two
// waits; a non-transient error returns on the first call without a wait.
func TestRetryGivesUpAndPassesOtherErrorsAtOnce(t *testing.T) {
	rec := &recorder{}
	fn, calls := flaky(5, 0)
	r := Retry{Attempts: 3, Base: time.Second, Max: time.Minute, Sleep: rec.sleep}
	var transient *TransientError
	if err := r.Do(context.Background(), fn); !errors.As(err, &transient) || *calls != 3 || len(rec.waits) != 2 {
		t.Fatalf("err %v calls %d waits %v", err, *calls, rec.waits)
	}
	rec.waits = nil
	n := 0
	if err := r.Do(context.Background(), func() error { n++; return ErrAuth }); !errors.Is(err, ErrAuth) || n != 1 || len(rec.waits) != 0 {
		t.Fatalf("err %v calls %d waits %v", err, n, rec.waits)
	}
	if err := (Retry{}).Do(context.Background(), func() error { return nil }); err == nil {
		t.Fatal("zero attempts accepted")
	}
}

// TestRetryUsesTheServerHintCappedByMax: RetryAfter replaces the exponential wait, and Max caps it.
func TestRetryUsesTheServerHintCappedByMax(t *testing.T) {
	rec := &recorder{}
	fn, _ := flaky(2, 90*time.Second)
	r := Retry{Attempts: 4, Base: time.Second, Max: time.Minute, Sleep: rec.sleep}
	r.Do(context.Background(), fn)
	if !slices.Equal(rec.waits, []time.Duration{time.Minute, time.Minute}) {
		t.Fatalf("waits %v", rec.waits)
	}
}

// TestRateLimitWaitsForTheOldestCall: limit 3 per 10 s: three calls pass at once, the fourth waits
// 10 s, and after the window has moved on the next call is free.
func TestRateLimitWaitsForTheOldestCall(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	rec := &recorder{clock: &now}
	limit, _ := NewRateLimit(3, 10*time.Second, func() time.Time { return now }, rec.sleep)
	for range 4 {
		limit.Wait(context.Background())
	}
	if !slices.Equal(rec.waits, []time.Duration{10 * time.Second}) {
		t.Fatalf("waits %v", rec.waits)
	}
	now = now.Add(30 * time.Second)
	limit.Wait(context.Background())
	if len(rec.waits) != 1 {
		t.Fatalf("waits %v", rec.waits)
	}
	if _, err := NewRateLimit(0, time.Second, time.Now, rec.sleep); err == nil {
		t.Fatal("a zero limit was accepted")
	}
}

// TestRateLimitNeverExceedsTheWindow: over 200 calls at 60 per minute, no 60-second window holds
// more than 60 call starts.
func TestRateLimitNeverExceedsTheWindow(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	rec := &recorder{clock: &now}
	limit, _ := NewRateLimit(60, time.Minute, func() time.Time { return now }, rec.sleep)
	var starts []time.Time
	for range 200 {
		limit.Wait(context.Background())
		starts = append(starts, now)
		now = now.Add(100 * time.Millisecond)
	}
	for i := range starts {
		n := 0
		for _, s := range starts[i:] {
			if s.Sub(starts[i]) < time.Minute {
				n++
			}
		}
		if n > 60 {
			t.Fatalf("%d calls in the window starting at call %d", n, i)
		}
	}
}
