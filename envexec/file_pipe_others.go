//go:build !linux

package envexec

import "os"

func pipeOverflowTime() int64 { return 0 }

func armPipeCheck(*os.File) {}

func writeLimited(dst, _ *os.File, data []byte, _ Size) bool {
	_, err := dst.Write(data)
	return err == nil
}

func (t *pipeTransfers) pipeProxyZeroCopy(p Pipe, src, dst, buffer *os.File) *pipeCollector {
	return t.pipeProxy(0, p, src, dst, buffer)
}
