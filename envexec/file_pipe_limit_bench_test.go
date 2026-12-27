package envexec

import (
	"io"
	"os"
	"strconv"
	"testing"
)

// Use the same connection path as Group. The trace sink isolates the cost
// of capturing data from filesystem throughput.
func BenchmarkPipeTransfer(b *testing.B) {
	const high = 1 << 60
	for _, m := range []struct {
		name string
		pipe Pipe
	}{
		{"Direct", Pipe{}},
		{"StdProxy", Pipe{Proxy: true, DisableZeroCopy: true}},
		{"ZeroCopy", Pipe{Proxy: true}},
		{"Limited", Pipe{TransferLimit: high}},
		{"LimitedTrace", Pipe{TransferLimit: high, Name: "trace", Limit: high}},
	} {
		b.Run(m.name, func(b *testing.B) {
			for _, size := range []int{8, 64, 256, 1024, 64 << 10, 1 << 20} {
				kind := "PingPong"
				if size >= 64<<10 {
					kind = "Bulk"
				}
				b.Run(kind+"/"+strconv.Itoa(size), func(b *testing.B) {
					var tr pipeTransfers
					open := func() (*os.File, *os.File) {
						r, w, pc, err := tr.connect(0, m.pipe, func() (*os.File, error) { return os.OpenFile(os.DevNull, os.O_WRONLY, 0) })
						if err != nil {
							b.Fatal(err)
						}
						b.Cleanup(func() {
							w.Close()
							r.Close()
							if pc != nil {
								<-pc.done
								pc.buffer.Close()
							}
						})
						return r, w
					}
					b.Cleanup(tr.Wait)
					r, w := open()
					data := make([]byte, size)
					done := make(chan error, 1)
					b.SetBytes(int64(size))
					if kind == "Bulk" {
						go func() { _, err := io.Copy(io.Discard, r); done <- err }()
						for b.Loop() {
							if _, err := w.Write(data); err != nil {
								b.Fatal(err)
							}
						}
					} else {
						back, echo := open()
						go func() {
							buf := make([]byte, size)
							defer echo.Close()
							for {
								if _, err := io.ReadFull(r, buf); err != nil {
									if err == io.EOF {
										err = nil
									}
									done <- err
									return
								}
								if _, err := echo.Write(buf); err != nil {
									done <- err
									return
								}
							}
						}()
						for b.Loop() {
							if _, err := w.Write(data); err != nil {
								b.Fatal(err)
							}
							if _, err := io.ReadFull(back, data); err != nil {
								b.Fatal(err)
							}
						}
					}
					w.Close()
					if err := <-done; err != nil {
						b.Fatal(err)
					}
				})
			}
		})
	}
}
