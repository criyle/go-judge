package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/filestore"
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

	// IdleLimit is the minimum continuous idle interval observed across all commands.
	// Direct callers should set it only for piped groups and use at least one
	// sampling interval. Zero disables idle detection.
	IdleLimit time.Duration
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
}

// Response defines worker response for single request
type Response struct {
	RequestID string
	Results   []Result
	Error     error
	store     filestore.FileStore
}

// Discard releases output when a client disconnects before receiving its result.
func (r Response) Discard() {
	r.DiscardFiles()
	r.DiscardCached()
}

// DiscardFiles releases inline files, leaving cached IDs intact.
func (r Response) DiscardFiles() {
	for _, res := range r.Results {
		for _, f := range res.Files {
			f.Close()
			os.Remove(f.Name())
		}
	}
}

// DiscardCached removes cached outputs whose IDs could not be delivered.
func (r Response) DiscardCached() {
	if r.store == nil {
		return
	}
	for _, res := range r.Results {
		for _, id := range res.FileIDs {
			r.store.Remove(id)
		}
	}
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
	return fmt.Sprintf("%+v", d)
}
