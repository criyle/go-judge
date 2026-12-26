package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/criyle/go-judge/envexec"
)

var (
	ErrInvalidIdleLimit     = errors.New("invalid idleLimit")
	ErrIdleLimitUnavailable = errors.New("idleLimit requires Linux cgroup CPU accounting")
	errIdleLimit            = errors.New("group idle limit exceeded")
)

// ValidateIdleLimit checks the converted request before submitting it to a worker.
func (req *Request) ValidateIdleLimit() error {
	if req.IdleLimit == 0 {
		return nil
	}
	if req.IdleLimit < 0 {
		return fmt.Errorf("%w: exceeds maximum duration", ErrInvalidIdleLimit)
	}
	if len(req.Cmd) < 2 || len(req.PipeMapping) == 0 {
		return fmt.Errorf("%w: requires at least two commands and a pipe mapping", ErrInvalidIdleLimit)
	}
	for i, p := range req.PipeMapping {
		if p.In == p.Out {
			return fmt.Errorf("%w: requires distinct endpoints for pipeMapping[%d]", ErrInvalidIdleLimit, i)
		}
	}
	return nil
}

// The existing per-process waiters sample CPU time. Require a common idle
// interval across all live members, including the interactor.
type idleMonitor struct {
	mu           sync.Mutex
	pipes        []envexec.PipeActivity
	lastActivity time.Time
	members      []idleProcess
	limit        time.Duration
	cancel       context.CancelCauseFunc
	stopped      bool
}

type idleProcess struct {
	group   *idleMonitor
	done    <-chan struct{}
	cpu     time.Duration
	lastCPU time.Duration
	since   time.Time
	sampled time.Time
}

func newIdleMonitor(n, pipes int, limit time.Duration, cancel context.CancelCauseFunc) *idleMonitor {
	m := &idleMonitor{members: make([]idleProcess, n), pipes: make([]envexec.PipeActivity, pipes), limit: limit, cancel: cancel}
	for i := range m.members {
		m.members[i].group = m
	}
	return m
}

// Once a participant exits, let normal EOF, exit status and time limits apply.
func (p *idleProcess) stop(ctx context.Context) {
	m := p.group
	m.mu.Lock()
	m.stopped = true
	m.mu.Unlock()

	// Don't let a cancelled process release its pipes while a peer can
	// still exit on EOF or SIGPIPE instead of the group cancellation.
	if context.Cause(ctx) == errIdleLimit {
		for i := range m.members {
			<-m.members[i].done
		}
	}
}

// Prorate the CPU budget when a waiter samples past the idle interval
// waiting for its peers. A full budget consumed in one tick is always activity.
func (p *idleProcess) cpuActive(cpu time.Duration, now time.Time) bool {
	budget := max(time.Millisecond, p.group.limit/100)
	return cpu-p.cpu >= max(budget, now.Sub(p.since)/100) || cpu-p.lastCPU >= budget
}

func (p *idleProcess) observe(done <-chan struct{}, usage envexec.Usage, now time.Time) {
	m := p.group
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	if !usage.TimeValid {
		p.since = time.Time{}
		return
	}
	for i := range m.pipes {
		if m.pipes[i].Changed() && now.After(m.lastActivity) {
			m.lastActivity = now
		}
	}
	// CPU activity, like a transfer, starts a new window for the whole group.
	// A peer whose counter has not moved already has a valid baseline.
	switch {
	case p.since.IsZero() || usage.Time < p.lastCPU:
		p.since, p.cpu = now, usage.Time
	case p.since.Before(m.lastActivity) && usage.Time == p.cpu:
		p.since = m.lastActivity
	case p.since.Before(m.lastActivity):
		p.since, p.cpu = now, usage.Time
	case p.cpuActive(usage.Time, now):
		m.lastActivity = now
		p.since, p.cpu = now, usage.Time
	}
	p.done, p.sampled, p.lastCPU = done, now, usage.Time
	if now.Sub(p.since) < m.limit || now.Sub(m.lastActivity) < m.limit {
		return
	}

	start, end := m.lastActivity, now
	for i := range m.members {
		member := &m.members[i]
		if member.since.IsZero() {
			return
		}
		select {
		case <-member.done:
			return
		default:
		}
		if member.since.After(start) {
			start = member.since
		}
		if member.sampled.Before(end) {
			end = member.sampled
		}
	}
	if end.Sub(start) >= m.limit {
		m.stopped = true
		m.cancel(errIdleLimit)
	}
}
