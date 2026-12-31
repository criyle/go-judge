package envexec

import (
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Keep 128 mappings open, sending one message to a different pipe every
// 10 ms. Measure process CPU separately from the intentional sleep.
func BenchmarkPipeSparse(b *testing.B) {
	const count = 128
	var tr pipeTransfers
	var readers, writers [count]*os.File
	b.Cleanup(tr.Wait)
	initial := runtime.NumGoroutine()
	for i := range count {
		r, w, _, err := tr.connect(i, Pipe{TransferLimit: 1 << 60}, nil)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { w.Close(); r.Close() })
		readers[i], writers[i] = r, w
	}
	time.Sleep(100 * time.Millisecond)
	goroutines := runtime.NumGoroutine() - initial
	cpu := func() int64 {
		var ts unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts); err != nil {
			b.Fatal(err)
		}
		return ts.Nano()
	}
	var data [8]byte
	start := cpu()
	b.ResetTimer()
	for i := range b.N {
		time.Sleep(10 * time.Millisecond)
		if _, err := writers[i%count].Write(data[:]); err != nil {
			b.Fatal(err)
		}
		if _, err := io.ReadFull(readers[i%count], data[:]); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(cpu()-start)/float64(b.N), "cpu-ns/op")
	b.ReportMetric(float64(goroutines)/count, "goroutines/pipe")
}
