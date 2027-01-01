package worker

import (
	"context"
	"time"

	"github.com/criyle/go-judge/envexec"
)

// default tick interval 100 ms
const defaultTickInterval = 100 * time.Millisecond

// effectiveTickInterval resolves the zero value used by embedded workers and servers.
func effectiveTickInterval(interval time.Duration) time.Duration {
	if interval == 0 {
		return defaultTickInterval
	}
	return interval
}

type waiter struct {
	tickInterval   time.Duration
	timeLimit      time.Duration
	clockTimeLimit time.Duration
	idle           *idleProcess
}

func (w *waiter) Wait(ctx context.Context, u envexec.Process) bool {
	clockTimeLimit := w.clockTimeLimit
	timeLimit := w.timeLimit
	if clockTimeLimit == 0 {
		clockTimeLimit = timeLimit
	}

	if w.idle != nil {
		if proc, ok := u.(interface{ CPUWait() (time.Duration, error) }); ok {
			w.idle.cpuWait = proc.CPUWait
		}
		defer w.idle.stop()
	}
	start := time.Now()

	ticker := time.NewTicker(w.tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false

		case <-u.Done():
			return false

		case <-ticker.C:
			if time.Since(start) > clockTimeLimit {
				return true
			}
			usage := u.Usage()
			if usage.Time > timeLimit {
				return true
			}
			if w.idle != nil {
				w.idle.observe(u.Done(), usage, time.Now())
			}
		}
	}
}
