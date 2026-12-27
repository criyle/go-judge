package envexec

import (
	"context"
	"runtime"
	"sort"
	"sync"

	"golang.org/x/sync/errgroup"
)

// Group defines the running instruction to run multiple
// exec in parallel restricted within cgroup
type Group struct {
	// Cmd defines Cmd running in parallel in multiple environments
	Cmd []*Cmd

	// Pipes defines the potential mapping between Cmd.
	// ensure nil is used as placeholder in correspond cmd
	Pipes []Pipe

	// NewStoreFile defines interface to create stored file
	NewStoreFile NewStoreFile
}

// PipeIndex defines the index of cmd and the fd of the that cmd
type PipeIndex struct {
	Index int
	Fd    int
}

// Pipe defines the pipe between parallel Cmd
type Pipe struct {
	// In, Out defines the pipe input source and output destination
	In, Out PipeIndex

	// CPUSet pins the proxy relay thread to the same cpuset as the commands.
	CPUSet string

	// Name defines copy out entry name if it is not empty and proxy is enabled
	Name string

	// Limit defines maximum bytes copy out from proxy and proxy will still
	// copy data after limit exceeded
	Limit Size

	// TransferLimit caps bytes sent by In, independently of the captured copy.
	// A nonzero limit enables a counting proxy even when Proxy is false.
	TransferLimit Size

	// Proxy creates 2 pipe and connects them by copying data
	Proxy bool

	// Disable no copy on Linux
	DisableZeroCopy bool
}

type cmdExit struct {
	report  func(int64)
	readers []func()
	outputs []int
}

func (e *cmdExit) closeInputs() {
	for _, stop := range e.readers {
		stop()
	}
}

// Run starts the cmd and returns exec results
func (r *Group) Run(ctx context.Context) ([]Result, error) {
	var transfers pipeTransfers
	for _, p := range r.Pipes {
		if p.TransferLimit > 0 {
			ctx, transfers.cancel = context.WithCancelCause(ctx)
			defer transfers.cancel(nil)
			break
		}
	}

	// prepare files
	fds, pipeToCollect, err := prepareFds(r, r.NewStoreFile, &transfers)
	if err != nil {
		transfers.Wait()
		closePipes(transfers.collectors)
		return nil, err
	}

	// wait all cmd to finish
	var g errgroup.Group
	result := make([]Result, len(r.Cmd))
	type exitEvent struct {
		index int
		at    int64
		seq   int
	}
	exitEvents := make(chan exitEvent, len(r.Cmd))
	for i, c := range r.Cmd {
		g.Go(func() error {
			exit := &cmdExit{report: func(at int64) {
				exitEvents <- exitEvent{index: i, at: at}
			}}
			exit.readers = transfers.inputs[i]
			if runtime.GOOS == "linux" && transfers.inputs != nil {
				for _, p := range r.Pipes {
					// Keep the writer available for final accounting until
					// the sender exits, even with a one-way mapping.
					if p.In.Index == i && (len(exit.readers) != 0 || (p.TransferLimit > 0 && !p.Proxy)) {
						exit.outputs = append(exit.outputs, p.In.Fd)
					}
				}
			}
			r, err := runSingle(ctx, c, fds[i], pipeToCollect[i], r.NewStoreFile, exit)
			result[i] = r
			if err != nil {
				result[i].Status = StatusInternalError
				result[i].Error = err.Error()
				return err
			}
			return nil
		})
	}
	err = g.Wait()
	// An anonymous relay can still have buffered output after its writer exits.
	transfers.Wait()
	close(exitEvents)
	events := make([]exitEvent, 0, len(r.Cmd))
	for event := range exitEvents {
		event.seq = len(events)
		events = append(events, event)
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		return events[i].seq < events[j].seq
	})
	for order, event := range events {
		result[event.index].ExitOrder = order + 1
	}
	if cause, ok := context.Cause(ctx).(*pipeOverflow); ok {
		source := &result[r.Pipes[cause.index].In.Index]
		source.Status = StatusOutputLimitExceeded
		// Preserve positive completion orders and zero (unknown) for all other results.
		source.ExitOrder = -(cause.index + 1)
	}
	return result, err
}

type pipeTransfers struct {
	sync.WaitGroup
	cancel     context.CancelCauseFunc
	collectors []pipeCollector
	inputs     map[int][]func()
}

type pipeOverflow struct{ index int }

func (*pipeOverflow) Error() string { return "pipe transfer limit exceeded" }

// IsPipeOverflow reports whether this group's transfer limit cancelled ctx.
func IsPipeOverflow(ctx context.Context) bool {
	_, ok := context.Cause(ctx).(*pipeOverflow)
	return ok
}
