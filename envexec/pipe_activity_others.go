//go:build !linux

package envexec

import "os"

type PipeActivity struct{}

func (*PipeActivity) open()                {}
func (*PipeActivity) close()               {}
func (*PipeActivity) watch(*os.File)       {}
func (*PipeActivity) Sample() (bool, bool) { return false, false }
