package envexec

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// PipeActivity watches the pipe inodes, without keeping any reader or writer
// open. All mappings in the group share a single nonblocking event queue.
type PipeActivity struct{ fd int }

func idleTime() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0
	}
	return ts.Nano()
}

func (a *PipeActivity) open() error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err == nil {
		a.fd = fd
	}
	return err
}
func (a *PipeActivity) close() { unix.Close(a.fd) }

func (a *PipeActivity) watch(f *os.File) error {
	_, err := unix.InotifyAddWatch(a.fd, "/proc/self/fd/"+strconv.FormatUint(uint64(f.Fd()), 10), unix.IN_ACCESS|unix.IN_MODIFY)
	return err
}

// Changed consumes the pending events. A queue overflow also means progress.
// Bound draining so a continuously busy pipe cannot starve the waiters.
func (a *PipeActivity) Changed() bool {
	var buf [4096]byte
	for i := 0; i < 64; i++ {
		n, err := unix.Read(a.fd, buf[:])
		if err == unix.EAGAIN {
			return i > 0
		}
		if err != nil || n < len(buf) {
			return true
		}
	}
	return true
}
