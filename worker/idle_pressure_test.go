package worker

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/criyle/go-judge/envexec"
)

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
