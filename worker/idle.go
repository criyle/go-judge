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
)

// Check the request and runtime support before enqueueing or starting stream I/O.
func (req *Request) checkIdleLimit(w Worker) error {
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
	if capable, ok := w.(interface{ SupportsIdleLimit() bool }); !ok || !capable.SupportsIdleLimit() {
		return ErrIdleLimitUnavailable
	}
	return nil
}

// The existing per-process waiters sample CPU time. Require a common idle
// interval across all live members, including the interactor.
type idleMonitor struct {
	mu           sync.Mutex
	pipes        *envexec.PipeActivity
	lastActivity time.Time
	members      []idleProcess
	reports      int
	limit        time.Duration
	cancel       context.CancelCauseFunc
	stopped      bool
}

type idleProcess struct {
	group    *idleMonitor
	done     <-chan struct{}
	cpu      time.Duration
	lastCPU  time.Duration
	since    time.Time
	sampled  time.Time
	reported bool
	cpuWait  func() (time.Duration, error)
	waitAt   time.Time
	waited   time.Duration
}

func newIdleMonitor(n, pipes int, limit time.Duration, cancel context.CancelCauseFunc) *idleMonitor {
	m := &idleMonitor{members: make([]idleProcess, n), limit: limit, cancel: cancel}
	for i := range m.members {
		m.members[i].group = m
	}
	if pipes > 0 {
		m.pipes = &envexec.PipeActivity{}
	}
	return m
}

// Once a participant exits, let normal EOF, exit status and time limits apply.
func (p *idleProcess) stop() {
	m := p.group
	m.mu.Lock()
	m.stopped = true
	m.mu.Unlock()
}

// Prorate the CPU budget when a waiter samples past the idle interval
// waiting for its peers. A full budget consumed in one tick is always activity.
func (p *idleProcess) cpuActive(cpu time.Duration, now time.Time) bool {
	budget := max(time.Millisecond, p.group.limit/100)
	return cpu-p.cpu >= max(budget, now.Sub(p.since)/100) || cpu-p.lastCPU >= budget
}

// Read the scheduler's stall counter outside the group lock, at the start
// of a quiet interval and again when the interval could trigger cancellation.
func (p *idleProcess) schedulerDelay(usage envexec.Usage, now time.Time) time.Duration {
	if p.cpuWait == nil || !usage.TimeValid || (!p.since.IsZero() && p.cpuActive(usage.Time, now)) {
		return 0
	}
	baseline := p.since.IsZero() || p.waitAt.Before(p.since)
	if !baseline && now.Sub(p.since) < p.group.limit {
		return 0
	}
	total, err := p.cpuWait()
	if err != nil {
		// CPU pressure is optional, including on cgroup v1.
		p.cpuWait = nil
		return 0
	}
	delay := total - p.waited
	p.waited, p.waitAt = total, now
	// After CPU activity the very next tick may already span the whole
	// limit. In that case allow for stalls since the previous reading,
	// capped at the length of this quiet interval.
	if delay < 0 || p.since.IsZero() || (baseline && now.Sub(p.since) < p.group.limit) {
		return 0
	}
	return min(delay, now.Sub(p.since))
}

func (p *idleProcess) observe(done <-chan struct{}, usage envexec.Usage, now time.Time) {
	m := p.group
	delay := p.schedulerDelay(usage, now)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	if !usage.TimeValid {
		p.since = time.Time{}
		return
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
	default:
		p.since = p.since.Add(delay)
	}
	p.done, p.sampled, p.lastCPU = done, now, usage.Time

	// Only the last waiter in a round checks the pipes and decides whether
	// to cancel. A faster waiter can refresh its CPU sample but counts once.
	if p.reported {
		return
	}
	p.reported = true
	m.reports++
	if m.reports < len(m.members) {
		return
	}
	m.reports = 0
	for i := range m.members {
		m.members[i].reported = false
	}
	if m.pipes != nil {
		changed, valid := m.pipes.Sample()
		if !valid {
			m.stopped = true
			return
		}
		if changed && now.After(m.lastActivity) {
			m.lastActivity = now
		}
	}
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
		m.cancel(envexec.NewIdleLimitError())
	}
}
