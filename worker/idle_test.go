package worker

import (
	"context"
	"testing"
	"time"

	"github.com/criyle/go-judge/envexec"
)

func TestIdleLimitCommonInterval(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, time.Second, cancel)
	start := time.Now()
	sample := func(i, ms, cpu int) {
		m.members[i].observe(nil, envexec.Usage{TimeValid: true, Time: time.Duration(cpu) * time.Microsecond},
			start.Add(time.Duration(ms)*time.Millisecond))
	}

	sample(0, 0, 0)
	sample(1, 200, 0)
	sample(0, 600, 5000)
	sample(0, 1100, 10000) // two increments reach the 1% budget
	sample(1, 1200, 0)
	sample(0, 2100, 10000)
	if ctx.Err() != nil {
		t.Fatal("idle before both processes completed a common interval")
	}
	sample(1, 2100, 0)
	if context.Cause(ctx) != errIdleLimit {
		t.Fatal("expected group idle cancellation")
	}
}

func TestIdleLimitBackgroundCPU(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perTick time.Duration
		idle    bool
	}{
		{"blocked runtime", 300 * time.Microsecond, true},
		{"computing", 80 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			m := newIdleMonitor(2, 0, 2*time.Second, cancel)
			start := time.Now()
			for i := range 21 {
				now := start.Add(time.Duration(i) * 100 * time.Millisecond)
				m.members[0].observe(nil, envexec.Usage{TimeValid: true, Time: time.Duration(i) * tc.perTick}, now)
				m.members[1].observe(nil, envexec.Usage{TimeValid: true}, now)
			}
			if got := context.Cause(ctx) == errIdleLimit; got != tc.idle {
				t.Fatalf("idle = %t, want %t", got, tc.idle)
			}
		})
	}
}

func TestIdleCPUStartsAfterCommunication(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, 2*time.Second, cancel)
	start := time.Now()
	for tick := range 25 {
		now := start.Add(time.Duration(tick) * 100 * time.Millisecond)
		if tick == 4 {
			m.lastIO = now
		}
		var cpu time.Duration
		if tick >= 2 {
			cpu = 19 * time.Millisecond
		}
		if tick >= 22 {
			cpu += time.Millisecond
		}
		for i := range m.members {
			m.members[i].observe(nil, envexec.Usage{TimeValid: true, Time: cpu}, now)
		}
		if tick < 24 && ctx.Err() != nil {
			t.Fatal("idle before the full interval following communication")
		}
	}
	if context.Cause(ctx) != errIdleLimit {
		t.Fatal("CPU consumed before communication delayed idle cancellation")
	}
}

func TestIdleLimitRequiresLiveSamples(t *testing.T) {
	for _, tc := range []string{"missing", "invalid", "exited", "timeout", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			m := newIdleMonitor(2, 0, time.Second, cancel)
			start := time.Now()
			done := make(chan struct{})
			valid := envexec.Usage{TimeValid: true}
			m.members[0].observe(nil, valid, start)
			if tc != "missing" {
				m.members[1].observe(done, valid, start)
			}
			switch tc {
			case "invalid":
				m.members[1].observe(done, envexec.Usage{}, start.Add(time.Millisecond))
			case "exited":
				close(done)
			case "timeout":
				m.members[1].stop()
			case "cancelled":
				cancel(context.Canceled)
			}
			m.members[0].observe(nil, valid, start.Add(time.Second))
			m.members[1].observe(done, valid, start.Add(time.Second))
			if context.Cause(ctx) == errIdleLimit {
				t.Fatal("unexpected idle cancellation")
			}
		})
	}
}
