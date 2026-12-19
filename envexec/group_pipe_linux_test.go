package envexec

import (
	"context"
	"testing"

	"golang.org/x/sys/unix"
)

type exitPipeEnv struct {
	stubEnvironment
	Process
	start func([]uintptr)
}

func (e *exitPipeEnv) Execve(_ context.Context, p ExecveParam) (Process, error) {
	if e.start != nil {
		e.start(p.Files)
	}
	return e, nil
}

func (*exitPipeEnv) Result() RunnerResult { return RunnerResult{} }
func (*exitPipeEnv) FinishedAt() int64    { return 1 }

func TestPipeWriteAfterPeerEOF(t *testing.T) {
	for _, proxy := range []bool{false, true} {
		writer := &exitPipeEnv{start: func(fds []uintptr) {
			// Simulate a writer that immediately responds to the reader's exit.
			if n, err := unix.Read(int(fds[0]), make([]byte, 1)); err != nil || n != 0 {
				t.Errorf("read: %d, %v, want EOF", n, err)
				return
			}
			_, err := unix.Write(int(fds[1]), []byte("x"))
			if (proxy && err != nil) || (!proxy && err != unix.EPIPE) {
				t.Errorf("proxy=%v: write returned %v", proxy, err)
			}
		}}
		wait := func(context.Context, Process) bool { return false }
		g := Group{
			Cmd: []*Cmd{{Environment: writer, Waiter: wait}, {Environment: &exitPipeEnv{}, Waiter: wait}},
			Pipes: []Pipe{
				{In: PipeIndex{0, 1}, Out: PipeIndex{1, 0}, Proxy: proxy, Activity: &PipeActivity{}},
				{In: PipeIndex{1, 1}, Out: PipeIndex{0, 0}, Activity: &PipeActivity{}},
			},
		}
		if _, err := g.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
