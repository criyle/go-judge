package envexec

import "os"

// Only limited mappings need a counting relay. Other mappings keep their
// existing direct, zero-copy or standard proxy path.
func (t *pipeTransfers) connect(index int, p Pipe, newStoreFile NewStoreFile) (*os.File, *os.File, *pipeCollector, error) {
	if p.TransferLimit == 0 {
		return pipe(p, newStoreFile)
	}
	return proxyPipe(p, newStoreFile, func(p Pipe, src, dst, buffer *os.File) *pipeCollector {
		done := make(chan struct{})
		var writeErr error
		t.Go(func() {
			defer close(done)
			defer src.Close()
			defer dst.Close()
			runWithCPUAffinity(p.CPUSet, func() {
				writeErr = t.forward(index, p, src, dst, buffer)
			})
		})
		if buffer == nil {
			return nil
		}
		return &pipeCollector{done: done, buffer: buffer, name: p.Name, limit: p.Limit, storage: true, writeErr: &writeErr}
	})
}

func (t *pipeTransfers) forward(index int, p Pipe, src, dst, buffer *os.File) (writeErr error) {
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
				if err := t.writeChunk(index, src, dst, buf[:n], remaining); err != nil {
					// Drain and account for output after an early reader exit.
					dst = nil
				}
			}
		}
		if overflow || err != nil {
			return writeErr
		}
	}
}
