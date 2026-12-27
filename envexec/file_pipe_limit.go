package envexec

import (
	"io"
	"math"
	"os"
	"sync"
	"time"
)

type relayFiles struct {
	src, writer *os.File // upstream read and write ends
	dst         *os.File // downstream write end
	buffer      *os.File // optional recording
}

func (t *pipeTransfers) startRelay(index int, p Pipe, f relayFiles) *pipeCollector {
	// Recorded bytes cannot exceed the transfer limit or the signed file size.
	p.Limit = min(p.Limit, p.TransferLimit, math.MaxInt64)
	done := make(chan struct{})
	var interrupt func()
	if !p.Proxy {
		if t.inputs == nil {
			t.inputs = make(map[int][]func())
		}
		// EPIPE and process exit may race. Finish waking the relay
		// before it snapshots the pending output.
		interrupt = sync.OnceFunc(func() {
			if f.src.SetReadDeadline(time.Now()) != nil {
				f.src.Close()
			}
			f.dst.Close()
		})
		t.inputs[p.Out.Index] = append(t.inputs[p.Out.Index], func() {
			interrupt()
			<-done
		})
	}
	var capture pipeCapture
	t.Go(func() {
		defer close(done)
		defer f.src.Close()
		defer f.dst.Close()
		runWithCPUAffinity(p.CPUSet, func() {
			capture = t.forward(index, p, f, interrupt)
		})
	})
	if f.buffer == nil {
		return nil
	}
	return &pipeCollector{done: done, buffer: f.buffer, name: p.Name, limit: p.Limit, storage: true, finish: capture.finish}
}

// Only the relay writes this state. The collector reads it after done.
type pipeCapture struct {
	err  error
	tail func() error
}

func (c *pipeCapture) finish() error {
	if c.tail != nil {
		return c.tail()
	}
	return c.err
}

const pipeBufferSize = 32 * 1024

func (t *pipeTransfers) forward(index int, p Pipe, f relayFiles, interrupt func()) (result pipeCapture) {
	src, dst, buffer := f.src, f.dst, f.buffer
	var watch pipeWatch
	watch.start(t, index, src, dst)
	defer watch.stop()
	buf := make([]byte, pipeBufferSize)
	remaining, capture := p.TransferLimit, p.Limit
	for {
		// Probe one byte past the boundary. Exactly N bytes followed by EOF
		// are valid, and byte N+1 must never reach the peer or the capture.
		if remaining < Size(len(buf)) {
			buf = buf[:remaining+1]
		}
		n, err := src.Read(buf)
		overflow := Size(n) > remaining
		if overflow {
			// Record the source before stopping peers, even if a write blocks.
			t.cancel(&pipeOverflow{index: index})
			n--
		}
		if n > 0 {
			remaining -= Size(n)
			if buffer != nil && capture > 0 {
				k := min(capture, Size(n))
				if _, err := buffer.Write(buf[:k]); err != nil {
					// A failed capture must not interrupt the actual transfer.
					result.err = err
					buffer = nil
				}
				capture -= k
			}
			if dst != nil {
				if write := watch.write(dst, buf[:n], remaining); write != nil {
					if !p.Proxy {
						err = write
					}
					// Only explicitly proxied pipes keep draining after reader exit.
					dst = nil
				}
			}
		}
		if overflow || err == io.EOF {
			return result
		}
		if err != nil {
			if interrupt != nil {
				interrupt()
			}
			if !p.Proxy {
				queued := result.disconnect(src, f.writer, buffer, min(remaining, capture))
				if queued > remaining {
					t.cancel(&pipeOverflow{index: index})
				}
			}
			return result
		}
	}
}
