package envexec

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Run real child processes so closing stdout is independent of process exit.
func TestIdlePipeHalfClose(t *testing.T) {
	for _, monitor := range []bool{false, true} {
		for _, proxy := range []bool{false, true} {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			command := func(script string) *Cmd {
				child := exec.CommandContext(ctx, "/bin/sh", "-c", script)
				env := &exitPipeEnv{start: func(fds []uintptr) {
					dup := func(fd uintptr) *os.File {
						n, err := unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
						if err != nil {
							t.Error(err)
							return nil
						}
						return os.NewFile(uintptr(n), "pipe")
					}
					in, out := dup(fds[0]), dup(fds[1])
					defer in.Close()
					defer out.Close()
					child.Stdin, child.Stdout = in, out
					if err := child.Start(); err != nil {
						t.Error(err)
					}
				}}
				return &Cmd{Environment: env, Waiter: func(context.Context, Process) bool {
					if err := child.Wait(); err != nil {
						t.Errorf("monitor=%v proxy=%v: %v", monitor, proxy, err)
					}
					return false
				}}
			}
			g := Group{
				Cmd: []*Cmd{
					command("echo ask; exec 1>&-; read reply && test \"$reply\" = ok"),
					command("read request && test \"$request\" = ask && ! read extra && echo ok"),
				},
				Pipes: []Pipe{
					{In: PipeIndex{0, 1}, Out: PipeIndex{1, 0}, Proxy: proxy},
					{In: PipeIndex{1, 1}, Out: PipeIndex{0, 0}, Proxy: proxy},
				},
			}
			if monitor {
				g.Activity = &PipeActivity{}
			}
			_, err := g.Run(ctx)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The reader has closed its input but is still alive when its peer writes.
func TestIdleReaderHalfClose(t *testing.T) {
	for _, monitor := range []bool{false, true} {
		ready, written := make(chan struct{}), make(chan struct{})
		reader := &Cmd{Environment: &exitPipeEnv{}, Waiter: func(context.Context, Process) bool {
			close(ready)
			<-written
			return false
		}}
		writer := &Cmd{Environment: &exitPipeEnv{start: func(fds []uintptr) {
			<-ready
			defer close(written)
			if _, err := unix.Write(int(fds[0]), []byte("x")); err != unix.EPIPE {
				t.Errorf("monitor=%v: got %v, want EPIPE", monitor, err)
			}
		}}, Waiter: func(context.Context, Process) bool { return false }}
		g := Group{Cmd: []*Cmd{writer, reader}, Pipes: []Pipe{{In: PipeIndex{0, 0}, Out: PipeIndex{1, 0}}}}
		if monitor {
			g.Activity = &PipeActivity{}
		}
		if _, err := g.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIdlePipeWriteAfterPeerEOF(t *testing.T) {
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
		g := Group{Activity: &PipeActivity{},
			Cmd: []*Cmd{{Environment: writer, Waiter: wait}, {Environment: &exitPipeEnv{}, Waiter: wait}},
			Pipes: []Pipe{
				{In: PipeIndex{0, 1}, Out: PipeIndex{1, 0}, Proxy: proxy},
				{In: PipeIndex{1, 1}, Out: PipeIndex{0, 0}},
			},
		}
		if _, err := g.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
