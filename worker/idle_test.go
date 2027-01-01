package worker

import (
	"context"
	"github.com/criyle/go-judge/envexec"
	"testing"
	"time"
)

type idleSample struct {
	member      int
	atMS, cpuUS int // elapsed milliseconds, cumulative CPU microseconds
}

func idleTicks(count, skewMS int, cpu func(member, tick int) int) []idleSample {
	samples := make([]idleSample, 0, 2*count)
	for tick := range count {
		for member := range 2 {
			samples = append(samples, idleSample{member, 100*tick + member*skewMS, cpu(member, tick)})
		}
	}
	return samples
}

func TestIdleLimitSamples(t *testing.T) {
	steady := func(perTick int) []idleSample {
		return idleTicks(21, 0, func(member, tick int) int {
			if member == 1 {
				return 0
			}
			return perTick * tick
		})
	}
	burst := func(which int) []idleSample {
		return idleTicks(19, 1, func(member, tick int) int {
			cpu := 950 * tick
			if member == which && tick >= 6 {
				cpu += 10000
			}
			return cpu
		})
	}
	spike := func(extra int) []idleSample {
		return idleTicks(14, 1, func(member, tick int) int {
			if member == 1 {
				return 200 * tick
			}
			return 900*tick + tick/11*extra
		})
	}
	for _, tc := range []struct {
		name     string
		limit    time.Duration
		samples  []idleSample
		cancelAt int // one-based, zero if the group must remain active
	}{
		{"synchronized at 200ms", 100 * time.Millisecond, []idleSample{
			{0, 100, 0}, {1, 100, 0}, {0, 200, 0}, {1, 200, 0},
		}, 4},
		{"staggered at 301ms", 100 * time.Millisecond, []idleSample{
			{0, 100, 0}, {1, 101, 0}, {0, 200, 0}, {1, 201, 0}, {0, 300, 0}, {1, 301, 0},
		}, 6},
		{"common interval", time.Second, []idleSample{
			{0, 0, 0}, {1, 200, 0}, {0, 600, 5000}, {0, 1100, 11000}, {1, 1200, 0}, {0, 2100, 11000}, {1, 2100, 0},
		}, 7},
		{"fast waiter must wait for peer", time.Second, []idleSample{
			{0, 0, 0}, {1, 10, 0}, {0, 1000, 0}, {1, 1010, 0}, {0, 1100, 0}, {0, 1200, 0}, {1, 1210, 20000}, {0, 2210, 0}, {1, 2210, 20000},
		}, 9},
		{"staggered first burst", time.Second, burst(0), 36},
		{"staggered second burst", time.Second, burst(1), 36},
		{"extra tick below budget", time.Second, spike(200), 24},
		{"extra tick full budget", time.Second, spike(10000), 0},
		{"blocked runtime", 2 * time.Second, steady(300), 42},
		{"at threshold", 2 * time.Second, steady(1000), 0},
		{"computing", 2 * time.Second, steady(80000), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cancelAt > len(tc.samples) {
				t.Fatal("expected cancellation outside sample sequence")
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			m := newIdleMonitor(2, 0, tc.limit, cancel)
			start := time.Now()
			for i, s := range tc.samples {
				m.members[s.member].observe(nil, envexec.Usage{TimeValid: true, Time: time.Duration(s.cpuUS) * time.Microsecond}, start.Add(time.Duration(s.atMS)*time.Millisecond))
				if got := idleCancelled(ctx); got != (tc.cancelAt == i+1) {
					t.Fatalf("sample %d %+v: cancelled=%v, want first cancellation at %d", i+1, s, got, tc.cancelAt)
				}
				if ctx.Err() != nil {
					return
				}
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

func TestIdleLimitRequiresPipeObservation(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 1, time.Second, cancel)
	start := time.Now()
	// The group has a mapping but the backend could not open the monitor.
	for tick := range 3 {
		for i := range m.members {
			m.members[i].observe(nil, envexec.Usage{TimeValid: true}, start.Add(time.Duration(tick)*time.Second))
		}
	}
	if ctx.Err() != nil {
		t.Fatal("unavailable pipe observation triggered cancellation")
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
			if idleCancelled(ctx) {
				t.Fatal("unexpected idle cancellation")
			}
			if tc == "invalid" {
				for i := range m.members {
					m.members[i].observe(nil, valid, start.Add(2*time.Second))
				}
				if !idleCancelled(ctx) {
					t.Fatal("expected cancellation after a fresh interval of valid samples")
				}
			}
		})
	}
}
