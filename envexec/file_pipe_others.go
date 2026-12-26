//go:build !linux

package envexec

import "os"

func queuedBytes(*os.File) Size { return 0 }

func closeAndCount(_, _ *os.File) Size { return 0 }

func (t *pipeTransfers) writeChunk(_ int, _, dst *os.File, b []byte, _ Size) error {
	_, err := dst.Write(b)
	return err
}

func pipeProxyZeroCopy(p Pipe, out1 *os.File, in2 *os.File, buffer *os.File) *pipeCollector {
	return pipeProxy(p, out1, in2, buffer)
}
