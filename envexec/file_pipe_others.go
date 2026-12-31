//go:build !linux

package envexec

import "os"

func pipeOverflowTime() int64 { return 0 }

func (t *pipeTransfers) pipeProxyZeroCopy(p Pipe, src, dst, buffer *os.File) *pipeCollector {
	return t.pipeProxy(0, p, src, dst, buffer)
}
