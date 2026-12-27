//go:build !linux

package envexec

import "os"

func (*cmdExit) keepPipeWriters(int, []Pipe) {}

func (*pipeCapture) disconnect(_, _, _ *os.File, _ Size) Size { return 0 }

type pipeWatch struct{}

func (*pipeWatch) start(*pipeTransfers, int, *os.File, *os.File) {}
func (*pipeWatch) stop()                                         {}
func (*pipeWatch) write(dst *os.File, b []byte, _ Size) error {
	_, err := dst.Write(b)
	return err
}

func pipeProxyZeroCopy(p Pipe, out1 *os.File, in2 *os.File, buffer *os.File) *pipeCollector {
	return pipeProxy(p, out1, in2, buffer)
}
