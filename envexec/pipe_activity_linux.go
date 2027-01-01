package envexec

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// PipeActivity watches the pipe inodes, without keeping any reader or writer
// open. All mappings in the group share a single nonblocking event queue.
type PipeActivity struct {
	fd     int
	active bool
}

func (a *PipeActivity) open() {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	a.fd, a.active = fd, err == nil
}

func (a *PipeActivity) close() {
	if a.active {
		unix.Close(a.fd)
		a.active = false
	}
}

func (a *PipeActivity) watch(f *os.File) {
	if !a.active {
		return
	}
	// Partial coverage cannot establish that the whole group is idle.
	if _, err := unix.InotifyAddWatch(a.fd, "/proc/self/fd/"+strconv.FormatUint(uint64(f.Fd()), 10), unix.IN_ACCESS|unix.IN_MODIFY); err != nil {
		a.close()
	}
}

// Sample reports whether any pipe progressed and whether observation is valid.
// Bound draining so a continuously busy pipe cannot starve the waiters.
func (a *PipeActivity) Sample() (changed, valid bool) {
	if !a.active {
		return false, false
	}
	var buf [4096]byte
	for i := 0; i < 64; i++ {
		n, err := unix.Read(a.fd, buf[:])
		if err == unix.EAGAIN {
			return changed, true
		}
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			a.close()
			return false, false
		}
		if n < len(buf) {
			return true, true
		}
		changed = true
	}
	// A full queue or repeated interruptions cannot establish idleness.
	return true, true
}
