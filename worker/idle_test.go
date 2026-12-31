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
	sample(0, 1100, 11000) // two increments reach 1% of the 1100 ms observed
	sample(1, 1200, 0)
	sample(0, 2100, 11000)
	if ctx.Err() != nil {
		t.Fatal("idle before both processes completed a common interval")
	}
	sample(1, 2100, 0)
	if !idleCancelled(ctx) {
		t.Fatal("expected group idle cancellation")
	}
}

func TestIdleLimitStaggeredCPU(t *testing.T) {
	// An early burst in one member must not leave their CPU windows out of
	// phase. After the burst both use 9.5 ms per second, below the 10 ms
	// budget even though the first member can be sampled for one extra tick.
	for _, burst := range []int{0, 1} {
		ctx, cancel := context.WithCancelCause(t.Context())
		m := newIdleMonitor(2, 0, time.Second, cancel)
		start := time.Now()
		for tick := range 19 {
			now := start.Add(time.Duration(tick) * 100 * time.Millisecond)
			for i := range m.members {
				cpu := time.Duration(tick) * 950 * time.Microsecond
				if i == burst && tick >= 6 {
					cpu += 10 * time.Millisecond
				}
				at := now.Add(time.Duration(i) * time.Millisecond)
				m.members[i].observe(nil, envexec.Usage{TimeValid: true, Time: cpu}, at)
			}
			if tick < 16 && ctx.Err() != nil {
				t.Fatal("idle before a full interval after CPU activity")
			}
		}
		if !idleCancelled(ctx) {
			t.Fatalf("member %d's earlier CPU burst prevented idle detection", burst)
		}
		cancel(nil)
	}
}

func TestIdleLimitExtraTickSpike(t *testing.T) {
	// Every ten ticks use at most 9.2 ms. The first waiter's extra tick
	// can exceed 1% on its own without making the full interval active.
	for _, extra := range []time.Duration{200 * time.Microsecond, 10 * time.Millisecond} {
		ctx, cancel := context.WithCancelCause(t.Context())
		m := newIdleMonitor(2, 0, time.Second, cancel)
		start := time.Now()
		for tick := range 14 {
			now := start.Add(time.Duration(tick) * 100 * time.Millisecond)
			cpu := time.Duration(tick)*900*time.Microsecond + time.Duration(tick/11)*extra
			m.members[0].observe(nil, envexec.Usage{TimeValid: true, Time: cpu}, now)
			m.members[1].observe(nil, envexec.Usage{TimeValid: true, Time: time.Duration(tick) * 200 * time.Microsecond}, now.Add(time.Millisecond))
		}
		if idle := idleCancelled(ctx); idle != (extra < time.Millisecond) {
			t.Errorf("extra CPU %v: idle = %v", extra, idle)
		}
		cancel(nil)
	}
}

func TestIdleLimitBackgroundCPU(t *testing.T) {
	for _, tc := range []struct {
		name    string
		perTick time.Duration
		idle    bool
	}{
		{"blocked runtime", 300 * time.Microsecond, true},
		{"at threshold", time.Millisecond, false},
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
			if got := idleCancelled(ctx); got != tc.idle {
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
			m.lastActivity = now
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
	if !idleCancelled(ctx) {
		t.Fatal("CPU consumed before communication delayed idle cancellation")
	}
}

func idleCancelled(ctx context.Context) bool {
	_, ok := context.Cause(ctx).(*envexec.IdleLimitError)
	return ok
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
			if idleCancelled(ctx) {
				t.Fatal("unexpected idle cancellation")
			}
		})
	}
}
