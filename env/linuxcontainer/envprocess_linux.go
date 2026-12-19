package linuxcontainer

import (
	"time"

	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-sandbox/runner"
	"golang.org/x/sys/unix"
)

var _ envexec.Process = &process{}

// process defines the running process
type process struct {
	rt         runner.Result
	done       chan struct{}
	cg         Cgroup
	finishedAt int64
}

func newProcess(run func() runner.Result, cg Cgroup, cgPool CgroupPool) *process {
	p := &process{
		done: make(chan struct{}),
		cg:   cg,
	}
	go func() {
		p.rt = run()
		p.finishedAt = p.rt.ExitTimeNS
		if p.finishedAt == 0 {
			var ts unix.Timespec
			if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err == nil {
				p.finishedAt = int64(ts.Sec)*1e9 + int64(ts.Nsec)
			}
		}
		p.collectUsage()
		close(p.done)
		if cgPool != nil {
			cgPool.Put(cg)
		}
	}()
	return p
}

func (p *process) collectUsage() {
	if p.cg == nil {
		return
	}
	if t, err := p.cg.CPUUsage(); err == nil {
		p.rt.Time = t
	}
	if m, err := p.cg.MaxMemory(); err == nil && m > 0 {
		p.rt.Memory = m
	}
	if pp, err := p.cg.ProcPeak(); err == nil && pp > 0 {
		p.rt.ProcPeak = pp
	}
}

func (p *process) Done() <-chan struct{} {
	return p.done
}

func (p *process) Result() envexec.RunnerResult {
	<-p.done
	return p.rt
}

func (p *process) FinishedAt() int64 {
	<-p.done
	return p.finishedAt
}

func (p *process) Usage() envexec.Usage {
	var (
		t     time.Duration
		m     envexec.Size
		valid bool
	)
	if p.cg != nil {
		var err error
		t, err = p.cg.CPUUsage()
		valid = err == nil
		m, _ = p.cg.CurrentMemory()
	}
	return envexec.Usage{
		TimeValid: valid,
		Time:      t,
		Memory:    m,
	}
}
