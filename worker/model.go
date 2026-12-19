package worker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/criyle/go-judge/envexec"
)

type Size = envexec.Size
type CmdCopyOutFile = envexec.CmdCopyOutFile
type PipeMap = envexec.Pipe
type PipeIndex = envexec.PipeIndex
type FileError = envexec.FileError

// Cmd defines command and limits to start a program using in envexec
type Cmd struct {
	Args  []string
	Env   []string
	Files []CmdFile

	CPULimit      time.Duration
	ClockLimit    time.Duration
	MemoryLimit   Size
	StackLimit    Size
	OutputLimit   Size
	ProcLimit     uint64
	OpenFileLimit uint64
	CPURateLimit  uint64
	CPUSetLimit   string

	CopyIn   map[string]CmdFile
	Symlinks map[string]string

	CopyOut         []CmdCopyOutFile
	CopyOutCached   []CmdCopyOutFile
	CopyOutMax      uint64
	CopyOutTruncate bool

	TTY               bool
	DataSegmentLimit  bool
	AddressSpaceLimit bool
}

// Request defines single worker request
type Request struct {
	RequestID   string
	Cmd         []Cmd
	PipeMapping []PipeMap
}

// ErrInvalidTransferLimit marks a pipe configuration that cannot enforce its limit.
var ErrInvalidTransferLimit = errors.New("invalid transferLimit")

// ValidateTransferLimits checks only mappings with a hard transfer limit.
func (r *Request) ValidateTransferLimits() error {
	for i, p := range r.PipeMapping {
		if p.TransferLimit == 0 {
			continue
		}
		if len(r.Cmd) < 2 {
			return fmt.Errorf("%w: pipeMapping[%d] requires at least two commands", ErrInvalidTransferLimit, i)
		}
		if p.In == p.Out {
			return fmt.Errorf("%w: pipeMapping[%d] requires distinct endpoints", ErrInvalidTransferLimit, i)
		}
		for _, end := range [...]PipeIndex{p.In, p.Out} {
			if end.Index < 0 || end.Index >= len(r.Cmd) || end.Fd < 0 {
				return fmt.Errorf("%w: pipeMapping[%d] invalid endpoint %d/%d", ErrInvalidTransferLimit, i, end.Index, end.Fd)
			}
		}
	}
	return nil
}

// Result defines single command response
type Result struct {
	Status     envexec.Status
	ExitOrder  int
	ExitStatus int
	Error      string
	Time       time.Duration
	RunTime    time.Duration
	Memory     Size
	ProcPeak   uint64
	Files      map[string]*os.File
	FileIDs    map[string]string
	FileError  []FileError

	TerminationReason string
	PipeIndex         *int
}

// Response defines worker response for single request
type Response struct {
	RequestID string
	Results   []Result
	Error     error
}

func (r Result) String() string {
	type Result struct {
		Status     envexec.Status
		ExitOrder  int
		ExitStatus int
		Error      string
		Time       time.Duration
		RunTime    time.Duration
		Memory     Size
		ProcPeak   uint64
		Files      map[string]string
		FileIDs    map[string]string
		FileError  []FileError
	}
	d := Result{
		Status:     r.Status,
		ExitOrder:  r.ExitOrder,
		ExitStatus: r.ExitStatus,
		Error:      r.Error,
		Time:       r.Time,
		RunTime:    r.RunTime,
		Memory:     r.Memory,
		ProcPeak:   r.ProcPeak,
		Files:      make(map[string]string),
		FileIDs:    r.FileIDs,
		FileError:  r.FileError,
	}
	for k, v := range r.Files {
		d.Files[k] = filepath.Base(v.Name())
	}
	s := fmt.Sprintf("%+v", d)
	if r.TerminationReason != "" {
		s += " TerminationReason:" + r.TerminationReason
	}
	if r.PipeIndex != nil {
		s += fmt.Sprintf(" PipeIndex:%d", *r.PipeIndex)
	}
	return s
}
