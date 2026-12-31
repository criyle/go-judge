package worker

import (
	"context"
	"testing"
	"time"

	"github.com/criyle/go-judge/envexec"
)

func TestIdleLimitWaitsForFreshGroupSamples(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, time.Second, cancel)
	start := time.Now()
	sample := func(member, ms, cpuMS int) {
		m.members[member].observe(nil, envexec.Usage{TimeValid: true, Time: time.Duration(cpuMS) * time.Millisecond}, start.Add(time.Duration(ms)*time.Millisecond))
	}

	// The second waiter starts 10 ms later. The first complete interval
	// spans only 990 ms, then the first waiter samples twice before its peer.
	sample(0, 0, 0)
	sample(1, 10, 0)
	sample(0, 1000, 0)
	sample(1, 1010, 0)
	sample(0, 1100, 0)
	sample(0, 1200, 0)
	sample(1, 1210, 20)
	if ctx.Err() != nil {
		t.Fatal("a fast waiter reused its peer's stale sample and missed CPU progress")
	}
	sample(0, 2210, 0)
	sample(1, 2210, 20)
	if !idleCancelled(ctx) {
		t.Fatal("expected idle cancellation one interval after the CPU burst")
	}
}
