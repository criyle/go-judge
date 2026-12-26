package envexec

import (
	"os"
	"sync/atomic"
)

// PipeActivity tracks progress in both directions of a single relay.
// One relay updates the counters and the group serializes calls to Changed.
type PipeActivity struct {
	src, dst             *os.File
	read, written        atomic.Uint64
	last                 uint64
	srcQueued, dstQueued int
}

func (a *PipeActivity) Read(b []byte) (int, error) {
	n, err := a.src.Read(b)
	a.read.Add(uint64(n))
	return n, err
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

// Changed tracks both kernel queues and bytes moving through the relay.
// A blocked write can leave data in the relay while the sender keeps writing.
func (a *PipeActivity) Changed() bool {
	src, dst := queuedBytes(a.src), queuedBytes(a.dst)
	n := a.read.Load() + a.written.Load()
	changed := n != a.last || src != a.srcQueued || dst != a.dstQueued
	a.last, a.srcQueued, a.dstQueued = n, src, dst
	return changed
}
