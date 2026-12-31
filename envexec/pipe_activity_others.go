//go:build !linux

package envexec

import "os"

type PipeActivity struct{}

func idleTime() int64                      { return 0 }
func (*PipeActivity) open() error          { return os.ErrInvalid }
func (*PipeActivity) close()               {}
func (*PipeActivity) watch(*os.File) error { return os.ErrInvalid }
func (*PipeActivity) Changed() bool        { return false }
