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

func (t *pipeTransfers) forward(index int, p Pipe, src, dst, buffer *os.File) (captureErr error) {
	limited := p.TransferLimit > 0
	remaining := p.TransferLimit
	capture := p.Limit
	if limited {
		armPipeCheck(dst)
	}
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
		}
		// Probe one extra byte without overflowing a MaxUint64 budget.
		if limited && remaining < Size(len(buf)) {
			buf = buf[:remaining+1]
		}
		n, readErr := src.Read(buf)
		overflow := limited && Size(n) > remaining
		if overflow {
			t.cancel(&pipeOverflow{index: index, at: pipeOverflowTime()})
			n--
		}
		if n == 0 {
			if overflow || readErr != nil {
				return
			}
			continue
		}
		if capture > 0 {
			k := min(capture, Size(n))
			if _, captureErr = buffer.Write(buf[:k]); captureErr != nil {
				capture = 0
			} else {
				capture -= k
			}
		}
		if limited {
			remaining -= Size(n)
		}
		if dst != nil {
			// After cancellation, offer the allowed prefix once. Retrying a
			// stalled final write could prevent the group from finishing.
			if overflow {
				armPipeCheck(dst)
				_, _ = dst.Write(buf[:n])
				return
			}
			var ok bool
			if limited {
				ok = writeLimited(dst, src, buf[:n], remaining)
			} else {
				_, err := dst.Write(buf[:n])
				ok = err == nil
			}
			if !ok {
				dst.Close()
				dst = nil
			}
		}
		if overflow || readErr != nil {
			return
		}
	}
	return
}
