package envexec

import (
	"io"
	"math"
	"os"
)

const pipeBufferSize = 32 * 1024

// Limited pipes always use proxy semantics. Keep draining after a broken
// downstream pipe so the final count and transcript are independent of exit order.
func (t *pipeTransfers) pipeProxy(index int, p Pipe, src, dst, buffer *os.File) *pipeCollector {
	var done chan struct{}
	var captureErr error
	var pc *pipeCollector
	if buffer != nil {
		done = make(chan struct{})
		p.Limit = min(p.Limit, math.MaxInt64)
		pc = &pipeCollector{
			done: done, buffer: buffer, name: p.Name,
			limit: p.Limit, storage: true, captureErr: &captureErr,
		}
	}
	relay := func() {
		defer src.Close()
		defer dst.Close()
		runWithCPUAffinity(p.CPUSet, func() {
			captureErr = t.forward(index, p, src, dst, buffer)
			if done != nil {
				close(done)
			}
			// Once an unlimited capture is complete, release its collector
			// and let io.Copy use the platform fast path for the rest.
			if p.TransferLimit == 0 {
				io.Copy(dst, src)
				dst.Close()
				io.Copy(io.Discard, src)
			}
		})
	}
	if p.TransferLimit > 0 {
		t.Go(relay)
	} else {
		go relay()
	}
	return pc
}

// Count bytes only when read. A blocked write naturally delays the next
// read, and a broken downstream pipe does not end counting or recording.
func (t *pipeTransfers) forward(index int, p Pipe, src io.Reader, dst io.Writer, buffer *os.File) (captureErr error) {
	limited := p.TransferLimit > 0
	remaining, capture := p.TransferLimit, p.Limit
	if buffer == nil {
		capture = 0
	}
	if !limited && capture == 0 {
		return nil
	}
	buf := make([]byte, pipeBufferSize)
	for limited || capture > 0 {
		if !limited {
			buf = buf[:min(Size(len(buf)), capture)]
		} else if remaining < Size(len(buf)) {
			// Probe one byte beyond the budget without overflowing MaxUint64.
			buf = buf[:remaining+1]
		}
		n, err := src.Read(buf)
		overflow := limited && Size(n) > remaining
		if overflow {
			t.cancel(&pipeOverflow{index: index, at: pipeOverflowTime()})
			n--
		}
		if capture > 0 && n > 0 {
			k := min(capture, Size(n))
			if _, captureErr = buffer.Write(buf[:k]); captureErr != nil {
				capture = 0
			} else {
				capture -= k
			}
		}
		if n > 0 && dst != nil {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				dst = nil
			}
		}
		if overflow || err != nil {
			break
		}
		if limited {
			remaining -= Size(n)
		}
	}
	return captureErr
}
