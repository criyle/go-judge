//go:build !windows

package envexec

import "os"

func (*pipeTransfers) openPipe() (*os.File, *os.File, error) {
	return os.Pipe()
}
