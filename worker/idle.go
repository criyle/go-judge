package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/criyle/go-judge/envexec"
)

var errIdleLimit = errors.New("group idle limit exceeded")

// ValidateIdleLimit checks the converted request before submitting it to a worker.
func (req *Request) ValidateIdleLimit() error {
	if req.IdleLimit == 0 {
		return nil
	}
	if req.IdleLimit < 0 {
		return fmt.Errorf("idleLimit exceeds maximum duration")
	}
	if len(req.Cmd) < 2 || len(req.PipeMapping) == 0 {
		return fmt.Errorf("idleLimit requires at least two commands and a pipe mapping")
	}
	for i, p := range req.PipeMapping {
		if p.In == p.Out {
			return fmt.Errorf("idleLimit requires distinct endpoints for pipeMapping[%d]", i)
		}
	}
	return nil
}

// The existing per-process waiters sample CPU time. Require a common idle
// interval across all live members, including the interactor.
type idleMonitor struct {
	mu      sync.Mutex
	pipes   []envexec.PipeActivity
	lastIO  time.Time
	members []idleProcess
	limit   time.Duration
	cancel  context.CancelCauseFunc
	stopped bool
}

type idleProcess struct {
	group   *idleMonitor
	done    <-chan struct{}
	cpu     time.Duration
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
func (p *idleProcess) stop() {
	p.group.mu.Lock()
	p.group.stopped = true
	p.group.mu.Unlock()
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
	p.done, p.sampled = done, now
	for i := range m.pipes {
		if m.pipes[i].Changed() && now.After(m.lastIO) {
			m.lastIO = now
		}
	}
	// Allow occasional runtime work (e.g. JVM housekeeping) while blocked.
	// Count cumulative CPU over the idle interval, with a 1% single-core budget.
	cpuBudget := max(time.Millisecond, m.limit/100)
	// Each member takes its own fresh CPU baseline after the last transfer.
	if p.since.IsZero() || p.since.Before(m.lastIO) || usage.Time < p.cpu || usage.Time-p.cpu >= cpuBudget {
		p.since, p.cpu = now, usage.Time
	}
	if now.Sub(p.since) < m.limit || now.Sub(m.lastIO) < m.limit {
		return
	}

	start, end := m.lastIO, now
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
