package winc

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/criyle/go-judge/envexec"
)

// Start the writer first so the return pipe is still open in the parent.
// A writer that inherits both ends of that pipe will never read EOF.
type orderedEnv struct {
	envexec.Environment
	started chan struct{}
	first   bool
}

func (e orderedEnv) Execve(ctx context.Context, param envexec.ExecveParam) (envexec.Process, error) {
	if e.first {
		defer close(e.started)
	} else {
		select {
		case <-e.started:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.Environment.Execve(ctx, param)
}

// Wait for the peer before overflowing so the test exercises a running job.
func TestPipeGroupCancellation(t *testing.T) {
	switch os.Getenv("GO_JUDGE_PIPE_ROLE") {
	case "writer":
		var ready [1]byte
		if _, err := io.ReadFull(os.Stdin, ready[:]); err != nil {
			os.Exit(2)
		}
		if ready[0] == 'i' {
			// Let the peer exit independently before the overflowing write.
			io.Copy(io.Discard, os.Stdin)
		}
		if _, err := os.Stdout.Write([]byte("ab")); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	case "independent":
		os.Stdout.Write([]byte("i"))
		os.Exit(1)
	case "peer":
		os.Stdout.Write([]byte("r"))
		time.Sleep(5 * time.Second)
		os.Exit(4)
	}
	b, err := NewBuilder(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := func(t *testing.T, role string) *envexec.Cmd {
		t.Helper()
		env, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { env.Destroy() })
		sink, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		return &envexec.Cmd{
			Environment: env, Args: []string{exe, "-test.run=^TestPipeGroupCancellation$"},
			Env:         []string{"SystemRoot=" + os.Getenv("SystemRoot"), "GO_JUDGE_PIPE_ROLE=" + role},
			Files:       []envexec.File{nil, nil, envexec.NewFileOpened(sink)},
			MemoryLimit: 256 << 20, TimeLimit: 3 * time.Second,
			Waiter: func(ctx context.Context, p envexec.Process) bool {
				select {
				case <-ctx.Done():
				case <-p.Done():
				}
				return false
			},
		}
	}
	for _, tc := range []struct {
		role string
		want envexec.Status
	}{
		{"peer", envexec.StatusGroupCancelled},
		{"independent", envexec.StatusNonzeroExitStatus},
	} {
		t.Run(tc.role, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			g := envexec.Group{
				Cmd: []*envexec.Cmd{command(t, "writer"), command(t, tc.role)},
				Pipes: []envexec.Pipe{
					{In: envexec.PipeIndex{Fd: 1}, Out: envexec.PipeIndex{Index: 1}, TransferLimit: 1, Proxy: tc.role == "independent"},
					{In: envexec.PipeIndex{Index: 1, Fd: 1}, Out: envexec.PipeIndex{}},
				},
			}
			if tc.role == "independent" {
				started := make(chan struct{})
				for i, c := range g.Cmd {
					c.Environment = orderedEnv{c.Environment, started, i == 0}
				}
			}
			res, err := g.Run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if res[0].Status != envexec.StatusOutputLimitExceeded || res[1].Status != tc.want || res[1].ExitStatus != 1 {
				t.Fatalf("expected writer OLE and peer %v: %+v", tc.want, res)
			}
		})
	}
}
