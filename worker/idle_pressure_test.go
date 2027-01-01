package worker

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/criyle/go-judge/envexec"
)

func TestIdleLimitPressureAcrossActivity(t *testing.T) {
	const tick = 100 * time.Millisecond
	for _, tc := range []struct {
		name            string
		activity        string
		limit, waitTick int
	}{
		{"peer", "peer", 1, 2},
		{"peer long window", "peer", 5, 2},
		{"pipe", "pipe", 1, 2},
		{"pipe long window", "pipe", 5, 2},
		{"wait before pipe", "pipe", 5, 1},
		{"self", "self", 1, 2},
		{"self long window", "self", 5, 2},
		{"wait before own activity", "self", 5, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, first := range []int{0, 1} {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				m := newIdleMonitor(2, 0, time.Duration(tc.limit)*tick, cancel)
				var wait time.Duration
				m.members[0].cpuWait = func() (time.Duration, error) { return wait, nil }
				start := time.Now()
				want := 1 + tc.limit
				if tc.waitTick > 1 {
					want++
				}
				for i := 0; i <= want; i++ {
					at := start.Add(time.Duration(i) * tick)
					if tc.activity == "pipe" && i == 0 {
						// The first round must finish before the pipe event.
						at = at.Add(time.Millisecond)
					}
					if i == tc.waitTick {
						wait = tick
					}
					for _, j := range []int{first, 1 - first} {
						u := envexec.Usage{TimeValid: true}
						if i > 0 && (tc.activity == "peer" && j == 1 || tc.activity == "self" && j == 0) {
							u.Time = 2 * time.Millisecond * time.Duration(tc.limit)
						}
						m.members[j].observe(nil, u, at)
					}
					if tc.activity == "pipe" && i == 1 {
						m.lastActivity = at
					}
					if idleCancelled(ctx) != (i == want) {
						t.Errorf("first=%d tick=%d cancelled=%v, want first cancellation at %d", first, i, ctx.Err(), want)
						break
					}
				}
			}
		})
	}
}

func TestIdleLimitShortWindowAfterActivity(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, defaultTickInterval, cancel)
	var waited time.Duration
	m.members[0].cpuWait = func() (time.Duration, error) { return waited, nil }
	start := time.Now()
	for tick, cpu := range []time.Duration{0, 2000, 2500, 2500} {
		if tick == 2 {
			waited = 99 * time.Millisecond
		}
		at := start.Add(time.Duration(tick) * defaultTickInterval)
		m.members[0].observe(nil, envexec.Usage{TimeValid: true, Time: cpu * time.Microsecond}, at)
		m.members[1].observe(nil, envexec.Usage{TimeValid: true}, at)
		if idleCancelled(ctx) != (tick == 3) {
			t.Fatalf("unexpected cancellation at tick %d: %v", tick, ctx.Err())
		}
	}
}

func TestIdleLimitStopsSamplingPressure(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, defaultTickInterval, cancel)
	calls := 0
	m.members[0].cpuWait = func() (time.Duration, error) {
		calls++
		return 0, nil
	}
	at := time.Now()
	usage := envexec.Usage{TimeValid: true}
	m.members[0].observe(nil, usage, at)
	m.members[1].stop()
	m.members[0].observe(nil, usage, at.Add(defaultTickInterval))
	if calls != 1 || ctx.Err() != nil {
		t.Fatalf("pressure reads=%d, cancellation=%v", calls, ctx.Err())
	}
}

func TestIdleLimitMissingPressure(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m := newIdleMonitor(2, 0, time.Second, cancel)
	start := time.Now()
	m.members[0].cpuWait = func() (time.Duration, error) { return 0, errors.ErrUnsupported }
	for _, at := range []time.Time{start, start.Add(time.Second)} {
		for i := range m.members {
			m.members[i].observe(nil, envexec.Usage{TimeValid: true}, at)
		}
	}
	if !idleCancelled(ctx) {
		t.Fatal("missing pressure metric prevented idle detection")
	}
}

type waitingForCPU struct {
	envexec.Process
	done  chan struct{}
	start time.Time
}

func (p waitingForCPU) Done() <-chan struct{} { return p.done }
func (p waitingForCPU) Usage() envexec.Usage {
	return envexec.Usage{TimeValid: true, Time: min(time.Since(p.start), 2*time.Second) / 200}
}
func (p waitingForCPU) CPUWait() (time.Duration, error) {
	return min(time.Since(p.start), 2*time.Second) * 99 / 100, nil
}

func TestIdleLimitExcludesSchedulerDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		m := newIdleMonitor(2, 0, time.Second, cancel)
		p := waitingForCPU{done: make(chan struct{}), start: time.Now()}
		defer close(p.done)
		w := waiter{tickInterval: defaultTickInterval, timeLimit: 4 * time.Second, idle: &m.members[0]}
		go w.Wait(ctx, p)
		for tick := 1; tick <= 33; tick++ {
			time.Sleep(100 * time.Millisecond)
			synctest.Wait()
			m.members[1].observe(p.done, envexec.Usage{TimeValid: true}, time.Now())
			if tick < 30 && ctx.Err() != nil {
				t.Fatalf("idle at tick %d while waiting for CPU", tick)
			}
		}
		if !idleCancelled(ctx) {
			t.Fatal("scheduler delay prevented later idle detection")
		}
	})
}
