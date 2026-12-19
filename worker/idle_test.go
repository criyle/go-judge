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
	sample(0, 600, 500)
	sample(0, 1100, 1000) // sub-millisecond increments add up to progress
	sample(1, 1200, 0)
	sample(0, 2100, 1000)
	if ctx.Err() != nil {
		t.Fatal("idle before both processes completed a common interval")
	}
	sample(1, 2100, 0)
	if context.Cause(ctx) != errIdleLimit {
		t.Fatal("expected group idle cancellation")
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
