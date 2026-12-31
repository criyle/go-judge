package envexec

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/creack/pty"
)

var (
	closedChan           chan struct{}
	errMultipleTTYInputs = errors.New("tty: multiple input not allowed")
)

func init() {
	closedChan = make(chan struct{})
	close(closedChan)
}

func prepareCmdFd(c *Cmd, count int, newFileStore NewStoreFile) (f []*os.File, p []pipeCollector, err error) {
	if c.TTY {
		return prepareCmdFdTTY(c, count, newFileStore)
	}
	return prepareCmdFdNoTty(c, count, newFileStore)
}

// prepare Files for tty input / output
func prepareCmdFdTTY(c *Cmd, count int, newStoreFile NewStoreFile) (f []*os.File, p []pipeCollector, err error) {
	var hasInput, hasOutput bool

	fPty, fTty, err := pty.Open()
	if err != nil {
		err = fmt.Errorf("failed to open tty %v", err)
		return nil, nil, err
	}
	sf := newSharedFile(fPty)
	// Keep the master alive while attaching the remaining streams, even
	// when stdin was already closed by the peer.
	sf.Acquire()
	defer sf.Close()

	files := make([]*os.File, count)
	pipeToCollect := make([]pipeCollector, 0)

	defer func() {
		if err != nil {
			closeFiles(files...)
			closeFiles(fTty, fPty)
		}
	}()

	for j, t := range c.Files {
		switch t := t.(type) {
		case nil: // ignore
		case *FileOpened:
			files[j] = t.File

		case *fileStreamIn:
			if hasInput {
				return nil, nil, errMultipleTTYInputs
			}
			hasInput = true

			files[j] = fTty
			// provide TTY
			sf.Acquire()
			t.start(sf)

		case *fileStreamOut:
			files[j] = fTty
			hasOutput = true
			// Provide TTY
			sf.Acquire()
			t.start(sf)

		case *FileReader:
			if hasInput {
				return nil, nil, errMultipleTTYInputs
			}
			hasInput = true

			files[j] = fTty

			// copy input
			sf.Acquire()
			go func() {
				defer sf.Close()
				io.Copy(fPty, t.Reader)
			}()

		case *FileInput:
			var f *os.File
			f, err = os.Open(t.Path)
			if err != nil {
				return nil, nil, fmt.Errorf("tty: open file %v: %w", t.Path, err)
			}
			files[j] = f

		case *FileCollector:
			files[j] = fTty
			if hasOutput {
				break
			}
			hasOutput = true

			done := make(chan struct{})
			buf, err := newStoreFile()
			if err != nil {
				return nil, nil, fmt.Errorf("tty: create store file: %w", err)
			}
			pipeToCollect = append(pipeToCollect, pipeCollector{done: done, buffer: buf, limit: t.Limit, name: t.Name, storage: true})

			sf.Acquire()
			go func() {
				defer close(done)
				defer sf.Close()
				io.CopyN(buf, fPty, int64(t.Limit)+1)
			}()

		case *FileWriter:
			files[j] = fTty
			if hasOutput {
				break
			}
			hasOutput = true

			sf.Acquire()
			go func() {
				defer sf.Close()
				io.Copy(t.Writer, fPty)
			}()

		default:
			return nil, nil, fmt.Errorf("tty: unknown file type: %T", t)
		}
	}
	return files, pipeToCollect, nil
}

func prepareCmdFdNoTty(c *Cmd, count int, newFileStore NewStoreFile) (f []*os.File, p []pipeCollector, err error) {
	files := make([]*os.File, count)
	pipeToCollect := make([]pipeCollector, 0)
	// record the same file to avoid multiple file open
	cf := make(map[string]*os.File)

	type collectorBatchResult struct {
		writePart *os.File
		readPart  *os.File
	}
	batchMap := make(map[string]collectorBatchResult)

	var batchCmds []OpenParam
	var batchMeta []struct {
		name   string
		isRead bool
	}
	defer func() {
		if err != nil {
			closeFiles(files...)
			for _, p := range pipeToCollect {
				<-p.done
				p.buffer.Close()
			}
			for _, res := range batchMap {
				if res.writePart != nil {
					res.writePart.Close()
				}
				if res.readPart != nil {
					res.readPart.Close()
				}
			}
		}
	}()

	for _, t := range c.Files {
		if tc, ok := t.(*FileCollector); ok && !tc.Pipe {
			if _, ok := cf[tc.Name]; ok {
				continue
			}
			if _, ok := batchMap[tc.Name]; ok {
				continue
			}

			batchCmds = append(batchCmds,
				OpenParam{Path: tc.Name, Flag: os.O_CREATE | os.O_WRONLY | os.O_TRUNC, Perm: 0777},
				OpenParam{Path: tc.Name, Flag: os.O_RDWR, Perm: 0777},
			)
			batchMeta = append(batchMeta,
				struct {
					name   string
					isRead bool
				}{tc.Name, false},
				struct {
					name   string
					isRead bool
				}{tc.Name, true},
			)
		}
	}

	if len(batchCmds) > 0 {
		results, err := c.Environment.Open(batchCmds)
		if err != nil {
			return nil, nil, fmt.Errorf("batch open: %w", err)
		}
		err = func() error {
			for i, res := range results {
				if res.Err != nil {
					return fmt.Errorf("container: %s: %w", batchMeta[i].name, res.Err)
				}
				meta := batchMeta[i]
				entry := batchMap[meta.name]
				if !meta.isRead {
					entry.writePart = res.File
				} else {
					entry.readPart = res.File
				}
				batchMap[meta.name] = entry
			}
			return nil
		}()
		if err != nil {
			for _, res := range results {
				if res.File != nil {
					res.File.Close()
				}
			}
			return nil, nil, err
		}
	}

	prepareFileCollector := func(t *FileCollector) (*os.File, error) {
		if f, ok := cf[t.Name]; ok {
			return f, nil
		}

		if t.Pipe {
			b, err := newPipeBuffer(t.Limit, newFileStore)
			if err != nil {
				return nil, fmt.Errorf("pipe: create: %w", err)
			}
			cf[t.Name] = b.W
			pipeToCollect = append(pipeToCollect, pipeCollector{done: b.Done, buffer: b.Buffer, limit: t.Limit, name: t.Name, storage: true})
			return b.W, nil
		} else {
			res := batchMap[t.Name]
			cf[t.Name] = res.writePart
			pipeToCollect = append(pipeToCollect, pipeCollector{done: closedChan, buffer: res.readPart, limit: t.Limit, name: t.Name})
			delete(batchMap, t.Name)
			return res.writePart, nil
		}
	}

	for j, t := range c.Files {
		switch t := t.(type) {
		case nil: // ignore
		case *FileOpened:
			files[j] = t.File

		case *FileReader:
			f, err := readerToFile(t.Reader)
			if err != nil {
				return nil, nil, fmt.Errorf("pipe: open reader: %w", err)
			}
			files[j] = f

		case *FileInput:
			f, err := os.Open(t.Path)
			if err != nil {
				return nil, nil, fmt.Errorf("pipe: open file %v: %w", t.Path, err)
			}
			files[j] = f

		case *FileCollector:
			f, err := prepareFileCollector(t)
			if err != nil {
				return nil, nil, err
			}
			files[j] = f

		case *FileWriter:
			_, w, err := newPipe(t.Writer, t.Limit)
			if err != nil {
				return nil, nil, fmt.Errorf("pipe: create: %w", err)
			}
			files[j] = w

		case *fileStreamIn:
			out, in, err := os.Pipe()
			if err != nil {
				return nil, nil, fmt.Errorf("pipe: stream in create: %w", err)
			}
			files[j] = out
			sf := newSharedFile(in)
			sf.Acquire()
			t.start(sf)

		case *fileStreamOut:
			out, in, err := os.Pipe()
			if err != nil {
				return nil, nil, fmt.Errorf("pipe: stream out create: %w", err)
			}
			files[j] = in
			sf := newSharedFile(out)
			sf.Acquire()
			t.start(sf)

		default:
			return nil, nil, fmt.Errorf("unknown file type: %T", t)
		}
	}
	return files, pipeToCollect, nil
}

// prepareFd returns fds, pipeToCollect fileToClose, error
func prepareFds(r *Group, newStoreFile NewStoreFile, transfers *pipeTransfers) (f [][]*os.File, p [][]pipeCollector, err error) {
	// prepare fd count
	fdCount, err := countFd(r)
	if err != nil {
		return nil, nil, err
	}

	// prepare files
	files := make([][]*os.File, len(fdCount))
	pipeToCollect := make([][]pipeCollector, len(fdCount))

	// newly opened files need to be closed
	defer func() {
		if err != nil {
			for _, fs := range files {
				closeFiles(fs...)
			}
			if r.Activity != nil {
				// A failed watch can leave both command and relay captures.
				// They are all in pipeToCollect, including limited relays.
				transfers.collectors = nil
				for _, collectors := range pipeToCollect {
					for _, pc := range collectors {
						<-pc.done
						pc.buffer.Close()
						if pc.storage {
							os.Remove(pc.buffer.Name())
						}
					}
				}
			}
		}
	}()

	// prepare cmd fd
	for i, c := range r.Cmd {
		files[i], pipeToCollect[i], err = prepareCmdFd(c, fdCount[i], newStoreFile)
		if err != nil {
			return nil, nil, fmt.Errorf("prepare fds: prepareCmdFd: %w", err)
		}
	}

	// prepare pipes
	for i, p := range r.Pipes {
		if files[p.Out.Index][p.Out.Fd] != nil {
			return nil, nil, fmt.Errorf("pipe: mapping to existing file descriptor: out %d/%d", p.Out.Index, p.Out.Fd)
		}
		if files[p.In.Index][p.In.Fd] != nil {
			return nil, nil, fmt.Errorf("pipe: mapping to existing file descriptor: in %d/%d", p.In.Index, p.In.Fd)
		}
		out, in, pc, err := transfers.connect(i, p, newStoreFile)
		if err != nil {
			return nil, nil, fmt.Errorf("pipe: create: %w", err)
		}
		files[p.Out.Index][p.Out.Fd] = out
		files[p.In.Index][p.In.Fd] = in

		if pc != nil {
			pipeToCollect[p.In.Index] = append(pipeToCollect[p.In.Index], *pc)
			if p.TransferLimit > 0 {
				transfers.collectors = append(transfers.collectors, *pc)
			}
		}
	}

	if r.Activity != nil {
		for _, p := range r.Pipes {
			if err := r.Activity.watch(files[p.In.Index][p.In.Fd]); err != nil {
				return nil, nil, err
			}
			if p.Proxy || p.TransferLimit > 0 {
				if err := r.Activity.watch(files[p.Out.Index][p.Out.Fd]); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	// null check
	for i, fds := range files {
		for j, f := range fds {
			if f == nil {
				return nil, nil, fmt.Errorf("null file for index/fd: %d/%d", i, j)
			}
		}
	}
	return files, pipeToCollect, nil
}

func countFd(r *Group) ([]int, error) {
	fdCount := make([]int, len(r.Cmd))
	for i, c := range r.Cmd {
		fdCount[i] = len(c.Files)
	}
	for _, pi := range r.Pipes {
		if pi.TransferLimit > 0 && pi.In == pi.Out {
			return nil, fmt.Errorf("pipe: identical input and output descriptor %v", pi.In)
		}
		for _, p := range []PipeIndex{pi.In, pi.Out} {
			if p.Index < 0 || p.Index >= len(r.Cmd) {
				return nil, fmt.Errorf("pipe: index out of range %v", p.Index)
			}
			if p.Fd < 0 {
				return nil, fmt.Errorf("pipe: negative fd %d", p.Fd)
			}
			if p.Fd < len(r.Cmd[p.Index].Files) && r.Cmd[p.Index].Files[p.Fd] != nil {
				return nil, fmt.Errorf("pipe: fd already occupied %v %v", p.Index, p.Fd)
			}
			if p.Fd+1 > fdCount[p.Index] {
				fdCount[p.Index] = p.Fd + 1
			}
		}
	}
	return fdCount, nil
}

// connect sets up each mapping once. Only a positive transfer limit
// needs a counting relay, regardless of the requested proxy mode.
func (t *pipeTransfers) connect(index int, p Pipe, newStoreFile NewStoreFile) (*os.File, *os.File, *pipeCollector, error) {
	if !p.Proxy && p.TransferLimit == 0 {
		out, in, err := t.openPipe()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("pipe: create: %w", err)
		}
		return out, in, nil, nil
	}
	out1, in1, out2, in2, err := t.pipe2()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("pipe: create: %w", err)
	}
	var buffer *os.File
	if p.Name != "" {
		// File sizes are signed even though the wire limit is unsigned.
		p.Limit = min(p.Limit, math.MaxInt64)
		buffer, err = newStoreFile()
		if err != nil {
			closeFiles(out1, in1, out2, in2)
			return nil, nil, nil, fmt.Errorf("pipe: create store file: %w", err)
		}
	}
	var pc *pipeCollector
	if p.TransferLimit > 0 || p.DisableZeroCopy {
		pc = t.pipeProxy(index, p, out1, in2, buffer)
	} else {
		pc = t.pipeProxyZeroCopy(p, out1, in2, buffer)
	}
	return out2, in1, pc, nil
}

func (t *pipeTransfers) pipe2() (out1 *os.File, in1 *os.File, out2 *os.File, in2 *os.File, err error) {
	out1, in1, err = t.openPipe()
	if err != nil {
		return
	}
	out2, in2, err = t.openPipe()
	if err != nil {
		out1.Close()
		in1.Close()
		return
	}
	return
}
