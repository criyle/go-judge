package envexec

import (
	"context"
	"os"
	"syscall"

	"github.com/criyle/go-sandbox/runner"
)

func closePipes(ptc []pipeCollector) {
	for _, p := range ptc {
		p.buffer.Close()
		os.Remove(p.buffer.Name())
	}
}

// runSingle runs Cmd inside the given environment and cgroup
func runSingle(pc context.Context, c *Cmd, fds []*os.File, ptc []pipeCollector, newStoreFile NewStoreFile, onExit *cmdExit) (result Result, err error) {
	m := c.Environment
	resultFileError := func(err error, fe []FileError) {
		result.Status = StatusFileError
		result.Error = err.Error()
		result.FileError = fe
		closePipes(ptc)
		if onExit != nil {
			onExit.closeInputs()
		}
		closeFiles(fds...)
	}
	// copyin
	if fe, err := runSingleCopyIn(m, c.CopyIn); err != nil {
		resultFileError(err, fe)
		return result, nil
	}
	// symlink
	if fe, err := symlink(m, c.SymLinks); err != nil {
		resultFileError(err, fe)
		return result, nil
	}

	// run cmd and wait for result
	rt, pipeCancelled := runSingleWait(pc, m, c, fds, onExit)

	// collect result
	files, fe, err := copyOutAndCollect(m, c, ptc, newStoreFile)
	result = Result{
		Status:     convertStatus(rt.Status),
		ExitStatus: rt.ExitStatus,
		Error:      rt.Error,
		Time:       rt.Time,
		RunTime:    rt.RunningTime,
		Memory:     rt.Memory,
		ProcPeak:   rt.ProcPeak,
		Files:      files,
		FileError:  fe,
	}
	// collect error (only if the process exits normally)
	if rt.Status == runner.StatusNormal && result.Error == "" {
		if err != nil {
			switch err := err.(type) {
			case runner.Status:
				result.Status = convertStatus(err)
			default:
				result.Status = StatusFileError
			}
			result.Error = err.Error()
		} else if len(fe) > 0 {
			result.Status = StatusFileError
			result.Error = fe[0].Message
		}
	}
	// Only a cancellation kill is collateral. Preserve faults and local limits.
	if pipeCancelled {
		result.Status = StatusGroupCancelled
	}
	if result.Time > c.TimeLimit {
		result.Status = StatusTimeLimitExceeded
	}
	if result.Memory > c.MemoryLimit {
		result.Status = StatusMemoryLimitExceeded
	}
	return result, nil
}

func runSingleCopyIn(m Environment, copyInFiles map[string]File) ([]FileError, error) {
	if len(copyInFiles) == 0 {
		return nil, nil
	}
	return copyIn(m, copyInFiles)
}

func runSingleWait(pc context.Context, m Environment, c *Cmd, fds []*os.File, onExit *cmdExit) (RunnerResult, bool) {
	// start the cmd (they will be canceled in other goroutines)
	ctx, cancel := context.WithCancel(pc)
	defer cancel()

	process, err := runSingleExecve(ctx, m, c, fds)
	if onExit != nil && (len(onExit.readers) != 0 || len(onExit.outputs) != 0) {
		// The Linux sandbox holds its pipe descriptors until exit. Keep the
		// return pipes open until the direct inputs stop accepting writes,
		// so a peer awakened by EOF immediately sees EPIPE.
		for _, fd := range onExit.outputs {
			defer fds[fd].Close()
			fds[fd] = nil
		}
		defer onExit.closeInputs()
	}
	closeFiles(fds...)
	if err != nil {
		return runner.Result{
			Status: runner.StatusRunnerError,
			Error:  err.Error(),
		}, false
	}

	// starts waiter to periodically check cpu usage
	timedOut := c.Waiter(ctx, process)
	// Freeze the per-process cause before Result waits for cleanup. A later
	// overflow in another command must not relabel an independent timeout.
	cancel()
	pipeCancelled := IsPipeOverflow(ctx)

	result := process.Result()
	if onExit != nil {
		onExit.report(process.FinishedAt())
	}
	if !pipeCancelled || timedOut {
		return result, false
	}
	// Some backends terminate a job without delivering a POSIX signal.
	if p, ok := process.(interface{ KilledByPipeLimit() bool }); ok {
		return result, result.Status == runner.StatusNonzeroExitStatus && p.KilledByPipeLimit()
	}
	killed := result.ExitStatus == int(syscall.SIGKILL) &&
		(result.Status == runner.StatusTimeLimitExceeded || result.Status == runner.StatusSignalled)
	return result, killed
}

func runSingleExecve(ctx context.Context, m Environment, c *Cmd, fds []*os.File) (Process, error) {
	extraMemoryLimit := c.ExtraMemoryLimit
	if extraMemoryLimit == 0 {
		extraMemoryLimit = defaultExtraMemoryLimit
	}

	memoryLimit := c.MemoryLimit + extraMemoryLimit

	var stackLimit Size
	if c.StackLimit > 0 {
		stackLimit = c.StackLimit
	}
	if stackLimit > memoryLimit {
		stackLimit = memoryLimit
	}

	// set running parameters
	execParam := ExecveParam{
		Args:  c.Args,
		Env:   c.Env,
		Files: getFdArray(fds),
		TTY:   c.TTY,
		Limit: Limit{
			Time:         c.TimeLimit,
			Memory:       memoryLimit,
			Proc:         c.ProcLimit,
			Stack:        stackLimit,
			Output:       c.OutputLimit,
			Rate:         c.CPURateLimit,
			OpenFile:     c.OpenFileLimit,
			CPUSet:       c.CPUSetLimit,
			DataSegment:  c.DataSegmentLimit,
			AddressSpace: c.AddressSpaceLimit,
		},
	}
	return m.Execve(ctx, execParam)
}
