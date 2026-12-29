package envexec

import (
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/creack/pty"
)

var (
	_ File = &FileReader{}
	_ File = &fileStreamIn{}
	_ File = &fileStreamOut{}
	_ File = &FileInput{}
	_ File = &FileCollector{}
	_ File = &FileWriter{}
	_ File = &FileOpened{}
)

// File defines interface of envexec files
type File interface {
	isFile()
}

// FileReader represent file input which can be fully read before exec
// or piped into exec
type FileReader struct {
	Reader io.Reader
	Stream bool
}

func (*FileReader) isFile() {}

// NewFileReader creates File input which can be fully read before exec.
// If pipe is required, use the FileStream to get the write end of pipe instead
func NewFileReader(r io.Reader) File {
	return &FileReader{Reader: r}
}

// FileStreamIn represent a input streaming pipe and the streamer is able to write
// to the write end of the pipe after pipe created. It is the callers
// responsibility to close the WritePipe
type FileStreamIn interface {
	File
	io.WriteCloser
	SetSize(*TerminalSize) error
}

// TerminalSize controls the size of the terminal if TTY is enabled
type TerminalSize struct {
	Rows uint16 // ws_row: Number of rows (in cells).
	Cols uint16 // ws_col: Number of columns (in cells).
	X    uint16 // ws_xpixel: Width in pixels.
	Y    uint16 // ws_ypixel: Height in pixels.
}

// streamFile may be closed before the worker creates the pipe. Publish
// either the real endpoint or EOF exactly once, and release each reference once.
type streamFile struct {
	ready chan struct{}
	init  sync.Once
	close sync.Once
	file  *sharedFile
}

func (f *streamFile) start(file *sharedFile) {
	f.init.Do(func() {
		f.file = file
		close(f.ready)
	})
	if f.file != file {
		file.Close()
	}
}

func (f *streamFile) Close() error {
	f.init.Do(func() { close(f.ready) })
	err := io.ErrClosedPipe
	f.close.Do(func() {
		err = nil
		if f.file != nil {
			err = f.file.Close()
		}
	})
	return err
}

type fileStreamIn struct{ streamFile }

func NewFileStreamIn() FileStreamIn {
	return &fileStreamIn{streamFile{ready: make(chan struct{})}}
}

func (*fileStreamIn) isFile() {}

func (f *fileStreamIn) Write(b []byte) (int, error) {
	<-f.ready
	if f.file == nil {
		return 0, io.EOF
	}
	return f.file.f.Write(b)
}

func (f *fileStreamIn) SetSize(s *TerminalSize) error {
	<-f.ready
	if f.file == nil {
		return io.ErrClosedPipe
	}
	return pty.Setsize(f.file.f, &pty.Winsize{Rows: s.Rows, Cols: s.Cols, X: s.X, Y: s.Y})
}

// FileStreamOut provides the read end of a command output pipe.
type FileStreamOut interface {
	File
	io.ReadCloser
}

type fileStreamOut struct {
	streamFile
	done <-chan struct{}
}

func NewFileStreamOut() FileStreamOut {
	return NewFileStreamOutWithDone(nil)
}

// NewFileStreamOutWithDone returns EOF if execution ends before pipe setup.
// Once a pipe exists its buffered output remains readable through EOF.
func NewFileStreamOutWithDone(done <-chan struct{}) FileStreamOut {
	return &fileStreamOut{streamFile: streamFile{ready: make(chan struct{})}, done: done}
}

func (*fileStreamOut) isFile() {}

func (f *fileStreamOut) Read(p []byte) (int, error) {
	select {
	case <-f.ready:
	case <-f.done:
		f.init.Do(func() { close(f.ready) })
	}
	if f.file == nil {
		return 0, io.EOF
	}
	return f.file.f.Read(p)
}

// FileInput represent file input which will be opened in read-only mode
type FileInput struct {
	Path string
}

func (*FileInput) isFile() {}

// NewFileInput creates file input which will be opened in read-only mode
func NewFileInput(p string) File {
	return &FileInput{Path: p}
}

// FileCollector represent pipe output which will be collected through pipe
type FileCollector struct {
	Name  string
	Limit Size
	Pipe  bool
}

func (*FileCollector) isFile() {}

// NewFileCollector creates file output which will be collected through pipe
func NewFileCollector(name string, limit Size, pipe bool) File {
	return &FileCollector{Name: name, Limit: limit, Pipe: pipe}
}

// FileWriter represent pipe output which will be piped out from exec
type FileWriter struct {
	Writer io.Writer
	Limit  Size
}

func (*FileWriter) isFile() {}

// NewFileWriter create File which will be piped out from exec
func NewFileWriter(w io.Writer, limit Size) File {
	return &FileWriter{Writer: w, Limit: limit}
}

// FileOpened represent file that is already opened
type FileOpened struct {
	File *os.File
}

func (*FileOpened) isFile() {}

// NewFileOpened creates file that contains already opened file and it will be closed
func NewFileOpened(f *os.File) File {
	return &FileOpened{File: f}
}

// FileToReader get a Reader from underlying file
// the reader need to be closed by caller explicitly
func FileToReader(f File) (io.ReadCloser, error) {
	switch f := f.(type) {
	case *FileOpened:
		return f.File, nil

	case *FileReader:
		return io.NopCloser(f.Reader), nil

	case *FileInput:
		file, err := os.Open(f.Path)
		if err != nil {
			return nil, err
		}
		return file, nil

	default:
		return nil, fmt.Errorf("file cannot open as reader: %T", f)
	}
}

type sharedFile struct {
	mu    sync.Mutex
	f     *os.File
	count int
}

func newSharedFile(f *os.File) *sharedFile {
	return &sharedFile{f: f, count: 0}
}

func (s *sharedFile) Acquire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
}

func (s *sharedFile) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
	if s.count == 0 {
		return s.f.Close()
	}
	return nil
}
