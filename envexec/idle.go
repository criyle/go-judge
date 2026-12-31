package envexec

import "syscall"

// IdleLimitError marks the instant when the monitor cancels a live group.
type IdleLimitError struct{ at int64 }

func NewIdleLimitError() *IdleLimitError { return &IdleLimitError{at: pipeOverflowTime()} }
func (*IdleLimitError) Error() string    { return "group idle limit exceeded" }

// Cancellation can close one member's pipes before another receives SIGKILL.
// Preserve exits before the decision and independent resource failures.
func (e *IdleLimitError) cancelled(at int64, r Result, c *Cmd) bool {
	if (at > 0 && at <= e.at) || r.Time > c.TimeLimit {
		return false
	}
	switch r.Status {
	case StatusAccepted:
		return true
	case StatusSignalled, StatusTimeLimitExceeded:
		return r.ExitStatus == int(syscall.SIGKILL) || r.ExitStatus == int(syscall.SIGPIPE)
	}
	return false
}
