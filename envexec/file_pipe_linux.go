package envexec

import (
	"io"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

var (
	devNull     *os.File
	devNullOnce sync.Once
)

// getDevNull returns a thread-safe, globally shared handle to /dev/null.
func getDevNull() *os.File {
	devNullOnce.Do(func() {
		var err error
		devNull, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			// If we can't open /dev/null on a Linux system, something is
			// fundamentally broken with the environment.
			panic("critical: failed to open " + os.DevNull + ": " + err.Error())
		}
	})
	return devNull
}

func (e *cmdExit) keepPipeWriters(index int, pipes []Pipe) {
	for _, p := range pipes {
		// Keep the writer available for final accounting until
		// the sender exits, even with a one-way mapping.
		if p.In.Index == index && (len(e.readers) != 0 || (p.TransferLimit > 0 && !p.Proxy)) {
			e.outputs = append(e.outputs, p.In.Fd)
		}
	}
}

// Fd would switch a pollable pipe into blocking mode, making it impossible
// to interrupt a read promptly when the downstream process exits.
func queuedBytes(src *os.File) Size {
	raw, err := src.SyscallConn()
	if err != nil {
		return 0
	}
	var n int
	raw.Control(func(fd uintptr) {
		n, _ = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
	})
	return Size(n)
}

// Close the only reader before counting: reading to save a trace would
// release a blocked writer. Linux keeps the queued data on the write end.
func (c *pipeCapture) disconnect(src, writer, buffer *os.File, limit Size) Size {
	if raw, err := writer.SyscallConn(); err == nil {
		var queued Size
		if err := raw.Control(func(fd uintptr) {
			src.Close()
			n, _ := unix.IoctlGetInt(int(fd), unix.TIOCINQ)
			queued = Size(n)
			if size := min(queued, limit); buffer != nil && size > 0 {
				c.keepTail(fd, buffer, int64(size))
			}
		}); err == nil {
			return queued
		}
	}

	// The sender exited first. Its queue is stable and can be drained now.
	queued := queuedBytes(src)
	if n := min(queued, limit); buffer != nil && n > 0 {
		src.SetReadDeadline(time.Time{})
		_, c.err = io.CopyN(buffer, src, int64(n))
	}
	return queued
}

// Keep the pipe alive without a reader until the sender has exited. Only
// then can the collector reopen it for reading without suppressing EPIPE.
func (c *pipeCapture) keepTail(fd uintptr, buffer *os.File, n int64) {
	dup, err := unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		c.err = err
		return
	}
	w := os.NewFile(uintptr(dup), "pipe tail")
	c.tail = func() error {
		defer w.Close()
		r, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(dup), os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.CopyN(buffer, r, n)
		return err
	}
}

// Check the upstream queue only when a downstream write stalls. This is
// a sampling interval, never a deadline for the reader to respond.
const pipeCheckInterval = 50 * time.Millisecond

type pipeWatch struct {
	pending atomic.Uint64 // remaining budget + 1 during a write, zero otherwise
	done    chan struct{}
}

func (w *pipeWatch) start(t *pipeTransfers, index int, src, dst *os.File) {
	w.done = make(chan struct{})
	t.Go(func() {
		tick := time.NewTicker(pipeCheckInterval)
		defer tick.Stop()
		var last uint64
		for {
			select {
			case <-w.done:
				return
			case <-tick.C:
				n := w.pending.Load()
				// A successful write strictly decreases the remaining budget.
				if n != 0 && n == last && queuedBytes(src) >= Size(n) && w.pending.Load() == n {
					t.cancel(&pipeOverflow{index: index})
					dst.Close()
					return
				}
				last = n
			}
		}
	})
}

func (w *pipeWatch) stop() { close(w.done) }

func (w *pipeWatch) write(dst *os.File, b []byte, left Size) error {
	w.pending.Store(uint64(left) + 1)
	_, err := dst.Write(b)
	w.pending.Store(0)
	return err
}

func pipeProxyZeroCopy(p Pipe, out1 *os.File, in2 *os.File, buffer *os.File) *pipeCollector {
	if p.Name == "" {
		go runWithCPUAffinity(p.CPUSet, func() {
			defer in2.Close()
			defer out1.Close()

			srcFd := int(out1.Fd())
			dstFd := int(in2.Fd())
			discardFd := int(getDevNull().Fd())
			dstBroken := false

			for {
				targetFd := dstFd
				if dstBroken {
					targetFd = discardFd
				}
				n, err := unix.Splice(srcFd, nil, targetFd, nil, 64*1024, unix.SPLICE_F_MOVE)
				if err != nil {
					if !dstBroken {
						dstBroken = true
						continue
					}
					break
				}
				if n == 0 {
					break
				}
			}
		})
		return nil
	}

	done := make(chan struct{})

	go func() {
		runWithCPUAffinity(p.CPUSet, func() {
			defer close(done)
			defer in2.Close()
			defer out1.Close()

			name := p.Name
			srcFd := int(out1.Fd())
			dstFd := int(in2.Fd())
			sideFd := int(buffer.Fd())
			discardFd := int(getDevNull().Fd())

			limit := int(p.Limit)
			totalProcessed := 0
			dstBroken := false

			for {
				// Determine chunk size (Standard Linux pipe capacity is 64KB)
				chunk := 64 * 1024
				if name != "" && totalProcessed < limit {
					remaining := limit - totalProcessed
					if chunk > remaining {
						chunk = remaining
					}
					if !dstBroken {
						n, err := unix.Tee(srcFd, dstFd, chunk, 0)
						if err != nil {
							dstBroken = true
							// Don't break; fall through to handle this chunk via Drain
						} else if n > 0 {
							// Successfully teed to destination, now move to storage
							_, err = unix.Splice(srcFd, nil, sideFd, nil, int(n), unix.SPLICE_F_MOVE)
							if err != nil {
								name = "" // Storage failed, stop future tee attempts
							}
							totalProcessed += int(n)
							continue
						} else {
							break // n == 0 (EOF)
						}
					} else {
						n, err := unix.Splice(srcFd, nil, sideFd, nil, chunk, unix.SPLICE_F_MOVE)
						if n <= 0 || err != nil {
							name = "" // Side-buffer failed or EOF
							if n == 0 {
								break
							}
							continue
						}
						totalProcessed += int(n)
						continue
					}
				}
				targetFd := dstFd
				if dstBroken {
					targetFd = discardFd
				}
				n, err := unix.Splice(srcFd, nil, targetFd, nil, chunk, unix.SPLICE_F_MOVE)
				if err != nil {
					if !dstBroken {
						dstBroken = true
						continue // Retry current chunk with devNullFd
					}
					break // Even draining to /dev/null failed
				}
				if n == 0 {
					break // EOF
				}
			}
		})
	}()

	return &pipeCollector{
		done:    done,
		buffer:  buffer,
		limit:   p.Limit,
		name:    p.Name,
		storage: true,
	}
}
