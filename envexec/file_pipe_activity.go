package envexec

import (
	"os"
	"sync/atomic"
)

// PipeActivity tracks progress in both directions of a single relay.
// One writer updates the counter and the group serializes calls to Changed.
type PipeActivity struct {
	src     *os.File
	dst     *os.File
	written atomic.Uint64
	last    uint64
	queued  int
}

func (a *PipeActivity) Write(b []byte) (int, error) {
	total := 0
	for len(b) > 0 {
		// A single large Write can block while the peer keeps reading.
		n, err := a.dst.Write(b[:min(len(b), 4096)])
		a.written.Add(uint64(n))
		total += n
		if err != nil {
			return total, err
		}
		b = b[n:]
	}
	return total, nil
}

// Changed also notices the reader draining data already in the kernel pipe.
func (a *PipeActivity) Changed() bool {
	n, queued := a.written.Load(), queuedBytes(a.dst)
	changed := n != a.last || queued != a.queued
	a.last, a.queued = n, queued
	return changed
}
