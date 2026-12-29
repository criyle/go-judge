package envexec

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// BenchmarkPipeProcess keeps only the relays in the benchmark process.
// Each operation is one full round trip between two independent processes.
func BenchmarkPipeProcess(b *testing.B) {
	for _, m := range []struct {
		name string
		pipe Pipe
	}{
		{"Direct", Pipe{}},
		{"StdProxy", Pipe{Proxy: true, DisableZeroCopy: true}},
		{"ZeroCopy", Pipe{Proxy: true}},
		{"Limited", Pipe{TransferLimit: 1 << 60}},
	} {
		for _, size := range []int{8, 1024, 32 << 10, 64 << 10, 256 << 10} {
			b.Run(m.name+"/"+strconv.Itoa(size), func(b *testing.B) {
				var tr pipeTransfers
				b.Cleanup(tr.Wait)
				open := func() (*os.File, *os.File) {
					r, w, _, err := tr.connect(0, m.pipe, nil)
					if err != nil {
						b.Fatal(err)
					}
					b.Cleanup(func() { r.Close(); w.Close() })
					return r, w
				}
				r, w := open()
				back, echo := open()
				peer := func(role string, in, out *os.File) *exec.Cmd {
					cmd := exec.CommandContext(b.Context(), os.Args[0], "-test.run=^TestPipePeer$")
					cmd.Env = append(os.Environ(), fmt.Sprintf("GO_JUDGE_PIPE_PEER=%s %d %d", role, size, b.N))
					cmd.ExtraFiles = []*os.File{in, out}
					cmd.Stderr = os.Stderr
					return cmd
				}
				sender, receiver := peer("send", back, w), peer("echo", r, echo)
				var result bytes.Buffer
				sender.Stdout = &result
				for _, cmd := range []*exec.Cmd{receiver, sender} {
					if err := cmd.Start(); err != nil {
						b.Fatal(err)
					}
					for _, f := range cmd.ExtraFiles {
						f.Close()
					}
				}
				sendErr := sender.Wait()
				echoErr := receiver.Wait()
				if sendErr != nil || echoErr != nil {
					b.Fatalf("send %v, echo %v, output %s", sendErr, echoErr, &result)
				}
				// Use the sender's clock to exclude startup, warmup and teardown.
				var ns int64
				if _, err := fmt.Fscan(&result, &ns); err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(ns)/float64(b.N), "ns/op")
			})
		}
	}
}

func TestPipePeer(t *testing.T) {
	args := os.Getenv("GO_JUDGE_PIPE_PEER")
	if args == "" {
		t.Skip("helper for BenchmarkPipeProcess")
	}
	var role string
	var size, n int
	if _, err := fmt.Sscan(args, &role, &size, &n); err != nil {
		t.Fatal(err)
	}
	in, out := os.NewFile(3, "in"), os.NewFile(4, "out")
	var start time.Time
	buf := make([]byte, size)
	for i := -8; i < n; i++ {
		if role == "send" {
			if i == 0 {
				start = time.Now()
			}
			buf[0] = byte(i)
			if _, err := out.Write(buf); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := io.ReadFull(in, buf); err != nil || buf[0] != byte(i) {
			t.Fatalf("round %d, got %d, err %v", i, buf[0], err)
		}
		if role == "echo" {
			if _, err := out.Write(buf); err != nil {
				t.Fatal(err)
			}
		}
	}
	if role == "send" {
		fmt.Println(time.Since(start).Nanoseconds())
	}
}
