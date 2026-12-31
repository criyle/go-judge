package envexec

import (
	"os"

	"golang.org/x/sys/windows"
)

func (t *pipeTransfers) openPipe() (*os.File, *os.File, error) {
	if t.cancel == nil {
		return os.Pipe()
	}
	// winc duplicates the selected standard handles for each child. Keep
	// every original end private, including the unmetered return pipe,
	// so a child cannot inherit its own writer and block waiting for EOF.
	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, 0); err != nil {
		return nil, nil, os.NewSyscallError("pipe", err)
	}
	return os.NewFile(uintptr(r), "|0"), os.NewFile(uintptr(w), "|1"), nil
}
