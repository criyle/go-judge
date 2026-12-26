package envexec

import (
	"io"
	"math"
	"os"
	"sync"
	"time"
)

// Only limited mappings need a counting relay. Other mappings keep their
// existing direct, zero-copy or standard proxy path.
func (t *pipeTransfers) connect(index int, p Pipe, newStoreFile NewStoreFile) (*os.File, *os.File, *pipeCollector, error) {
	if p.TransferLimit == 0 {
		return pipe(p, newStoreFile)
	}
	// Recorded bytes cannot exceed the transfer limit or the signed file size.
	p.Limit = min(p.Limit, p.TransferLimit, math.MaxInt64)
	return proxyPipe(p, newStoreFile, func(src, writer, dst, buffer *os.File) *pipeCollector {
		done := make(chan struct{})
		var interrupt func()
		if !p.Proxy {
			if t.inputs == nil {
				t.inputs = make(map[int][]func())
			}
			// Both EPIPE and process exit may interrupt the relay. Complete the
			// wake-up once, before the relay clears its deadline for capture.
			interrupt = sync.OnceFunc(func() {
				if src.SetReadDeadline(time.Now()) != nil {
					src.Close()
				}
				dst.Close()
			})
			t.inputs[p.Out.Index] = append(t.inputs[p.Out.Index], func() {
				interrupt()
				<-done
			})
		}
		var writeErr error
		t.Go(func() {
			defer close(done)
			defer src.Close()
			defer dst.Close()
			runWithCPUAffinity(p.CPUSet, func() {
				writeErr = t.forward(index, p, src, writer, dst, buffer, interrupt)
			})
		})
		if buffer == nil {
			return nil
		}
		return &pipeCollector{done: done, buffer: buffer, name: p.Name, limit: p.Limit, storage: true, writeErr: &writeErr}
	})
}

func (t *pipeTransfers) forward(index int, p Pipe, src, writer, dst, buffer *os.File, interrupt func()) (writeErr error) {
	buf := make([]byte, 32*1024)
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
					writeErr = err
					buffer = nil
				}
				capture -= k
			}
			if dst != nil {
				if write := t.writeChunk(index, src, dst, buf[:n], remaining); write != nil {
					if !p.Proxy {
						err = write
					}
					// Only explicitly proxied pipes keep draining after reader exit.
					dst = nil
				}
			}
		}
		if overflow || err == io.EOF {
			return writeErr
		}
		if err != nil {
			if interrupt != nil {
				interrupt()
			}
			// Take a bounded snapshot, never wait for new writes after disconnect.
			queued := queuedBytes(src)
			if queued > remaining {
				t.cancel(&pipeOverflow{index: index})
			}
			if n := min(queued, remaining, capture); buffer != nil && n > 0 {
				src.SetReadDeadline(time.Time{})
				tail := &io.LimitedReader{R: src, N: int64(n)}
				_, writeErr = io.Copy(buffer, tail)
				remaining -= n - Size(tail.N)
			}
			// Capturing the tail can unblock another write. Account for all
			// bytes accepted up to the point that further writes return EPIPE.
			if !p.Proxy && closeAndCount(src, writer) > remaining {
				t.cancel(&pipeOverflow{index: index})
			}
			return writeErr
		}
	}
}
