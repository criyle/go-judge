package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/filestore"
)

const maxWaiting = 512

var (
	// ErrNotStarted indicates that Submit was called before Start.
	ErrNotStarted = errors.New("worker is not started")
	// ErrShuttingDown indicates that the worker has begun shutting down.
	ErrShuttingDown = errors.New("worker is shutting down")
	// ErrQueueFull indicates that the batch queue cannot accept another request.
	ErrQueueFull = errors.New("worker queue is full")
)

// EnvironmentPool defines pools for environment to be used to execute commands
type EnvironmentPool interface {
	Get() (envexec.Environment, error)
	Put(envexec.Environment)
	Destroy()
}

// Config defines worker configuration
type Config struct {
	FileStore             filestore.FileStore
	EnvironmentPool       EnvironmentPool
	Parallelism           int
	WorkDir               string
	TimeLimitTickInterval time.Duration
	ExtraMemoryLimit      envexec.Size
	OutputLimit           envexec.Size
	CopyOutLimit          envexec.Size
	OpenFileLimit         uint64
	ExecObserver          func(Response)
	CPUSets               []string
	DisableIdleLimit      bool
}

// Worker defines interface for executor
type Worker interface {
	Start()
	Submit(context.Context, *Request) Response
	Execute(context.Context, *Request) <-chan Response
	Stat() Stat
	Shutdown()
}

// Stat stores the statistic of the Worker
type Stat struct {
	Queue   int
	Running int
}

// worker defines executor worker
type worker struct {
	fs          filestore.FileStore
	envPool     EnvironmentPool
	parallelism int
	workDir     string

	timeLimitTickInterval time.Duration
	extraMemoryLimit      envexec.Size
	outputLimit           envexec.Size
	copyOutLimit          envexec.Size
	openFileLimit         uint64
	cpuSets               []string
	disableIdleLimit      bool

	execObserver func(Response)

	startOnce sync.Once
	stopOnce  sync.Once
	stateMu   sync.RWMutex
	wg        sync.WaitGroup
	workCh    chan workRequest
	done      chan struct{}
	running   atomic.Int32
}

type workRequest struct {
	*Request
	context.Context
	started  chan struct{}
	resultCh chan Response
}

// New creates new worker
func New(conf Config) Worker {
	return &worker{
		fs:                    conf.FileStore,
		envPool:               conf.EnvironmentPool,
		parallelism:           conf.Parallelism,
		workDir:               conf.WorkDir,
		timeLimitTickInterval: conf.TimeLimitTickInterval,
		extraMemoryLimit:      conf.ExtraMemoryLimit,
		outputLimit:           conf.OutputLimit,
		copyOutLimit:          conf.CopyOutLimit,
		openFileLimit:         conf.OpenFileLimit,
		cpuSets:               conf.CPUSets,
		disableIdleLimit:      conf.DisableIdleLimit,
		execObserver:          conf.ExecObserver,
	}
}

// Start starts worker loops with given parallelism
func (w *worker) Start() {
	w.startOnce.Do(func() {
		w.stateMu.Lock()
		defer w.stateMu.Unlock()
		w.workCh = make(chan workRequest, maxWaiting)
		w.done = make(chan struct{})
		if len(w.cpuSets) > 0 {
			for _, cpuset := range w.cpuSets {
				w.wg.Go(func() { w.loop(cpuset) })
			}
		} else {
			for i := 0; i < w.parallelism; i++ {
				w.wg.Go(func() { w.loop("") })
			}
		}
	})
}

// Submit waits for a FIFO worker. Cancellation can return early only while
// queued. Once dequeued the caller must collect any output from the worker.
func (w *worker) Submit(ctx context.Context, req *Request) Response {
	if err := ctx.Err(); err != nil {
		return Response{RequestID: req.RequestID, Error: err}
	}
	if err := req.checkIdleLimit(w); err != nil {
		return Response{RequestID: req.RequestID, Error: err}
	}
	job := workRequest{
		Request:  req,
		Context:  ctx,
		started:  make(chan struct{}),
		resultCh: make(chan Response, 1),
	}
	if err := w.enqueue(job); err != nil {
		return Response{RequestID: req.RequestID, Error: err}
	}
	select {
	case result := <-job.resultCh:
		return result
	case <-ctx.Done():
		select {
		case <-job.started:
			return <-job.resultCh
		default:
			return Response{RequestID: req.RequestID, Error: ctx.Err()}
		}
	}
}

func (w *worker) enqueue(job workRequest) error {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	if w.workCh == nil {
		return ErrNotStarted
	}
	select {
	case <-w.done:
		return ErrShuttingDown
	default:
	}
	select {
	case w.workCh <- job:
		return nil
	default:
		return ErrQueueFull
	}
}

// Execute will execute the request in a new goroutine, bypassing the normal
// parallelism limit. This is intentional for interactive sessions: they must
// remain available even while the batch queue is saturated.
func (w *worker) Execute(ctx context.Context, req *Request) <-chan Response {
	if err := req.checkIdleLimit(w); err != nil {
		ch := make(chan Response, 1)
		ch <- Response{RequestID: req.RequestID, Error: err}
		return ch
	}
	return w.execute(ctx, req)
}

// PrepareStream validates req before stream I/O starts and defers execution
// until the streams are ready. The caller must not modify req after this call.
func PrepareStream(w Worker, req *Request) (func(context.Context) <-chan Response, error) {
	if err := req.checkIdleLimit(w); err != nil {
		return nil, err
	}
	execute := w.Execute
	if native, ok := w.(*worker); ok {
		execute = native.execute
	}
	return func(ctx context.Context) <-chan Response { return execute(ctx, req) }, nil
}

func (w *worker) execute(ctx context.Context, req *Request) <-chan Response {
	ch := make(chan Response, 1)
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	select {
	case <-w.done:
		ch <- Response{RequestID: req.RequestID, Error: ErrShuttingDown}
		return ch
	default:
	}
	w.wg.Go(func() {
		ch <- w.workDoCmd(ctx, req, "")
	})
	return ch
}

func (w *worker) Stat() Stat {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return Stat{
		Queue:   len(w.workCh),
		Running: int(w.running.Load()),
	}
}

// Shutdown waits all worker to finish
func (w *worker) Shutdown() {
	w.stopOnce.Do(func() {
		w.stateMu.Lock()
		if w.done == nil {
			w.stateMu.Unlock()
			return
		}
		close(w.done)
		close(w.workCh)
		w.stateMu.Unlock()
		w.wg.Wait()
		w.envPool.Destroy()
	})
}

func (w *worker) loop(cpuset string) {
	for req := range w.workCh {
		// Publish dequeue before checking cancellation so Submit cannot abandon
		// a job that may already be producing output.
		close(req.started)
		select {
		case <-w.done:
			req.resultCh <- Response{RequestID: req.RequestID, Error: ErrShuttingDown}
		case <-req.Context.Done():
			req.resultCh <- Response{RequestID: req.RequestID, Error: req.Context.Err()}
		default:
			req.resultCh <- w.workDoCmd(req.Context, req.Request, cpuset)
		}
	}
}

// SupportsIdleLimit reports whether this worker can sample CPU usage.
func (w *worker) SupportsIdleLimit() bool {
	return runtime.GOOS == "linux" && !w.disableIdleLimit
}

func (w *worker) workDoCmd(ctx context.Context, req *Request, cpuset string) Response {
	w.running.Add(1)
	defer w.running.Add(-1)

	var rt Response
	if len(req.Cmd) == 1 {
		rt = w.workDoSingle(ctx, req, cpuset)
	} else {
		rt = w.workDoGroup(ctx, req.Cmd, req.PipeMapping, cpuset, req.IdleLimit)
	}
	rt.RequestID = req.RequestID
	rt.store = w.fs
	if w.execObserver != nil {
		w.execObserver(rt)
	}
	return rt
}

func (w *worker) workDoSingle(ctx context.Context, req *Request, cpuset string) (rt Response) {
	// Direct callers bypass request conversion and single commands ignore mappings.
	for i, p := range req.PipeMapping {
		if p.TransferLimit > 0 {
			return Response{Error: fmt.Errorf("pipeMapping[%d] transferLimit requires multiple commands", i)}
		}
	}
	rc := req.Cmd[0]
	c, err := w.prepareCmd(rc, make(map[string]bool), cpuset, nil)
	if err != nil {
		rt.Error = err
		return
	}
	// prepare environment
	env, err := w.envPool.Get()
	if err != nil {
		return Response{Results: []Result{{
			Status: envexec.StatusInternalError,
			Error:  fmt.Sprintf("failed to get environment %v", err),
		}}}
	}
	defer w.envPool.Put(env)
	c.Environment = env

	s := &envexec.Single{
		Cmd:          c,
		NewStoreFile: w.fs.New,
	}
	result, err := s.Run(ctx)
	if err != nil {
		rt.Error = err
		return
	}
	res := w.convertResult(result, rc)
	rt.Results = []Result{res}
	return
}

func (w *worker) workDoGroup(ctx context.Context, rc []Cmd, pm []PipeMap, cpuset string, idleLimit time.Duration) (rt Response) {
	var idle *idleMonitor
	if idleLimit > 0 {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		idle = newIdleMonitor(len(rc), len(pm), idleLimit, cancel)
	}
	var rts []Result
	cs := make([]*envexec.Cmd, 0, len(rc))
	pipes := make([]PipeMap, 0, len(pm))
	for _, p := range pm {
		p.CPUSet = cpuset
		pipes = append(pipes, p)
	}
	pipeFileNames := preparePipeNames(pm, len(rc))
	for i, cc := range rc {
		var member *idleProcess
		if idle != nil {
			member = &idle.members[i]
		}
		c, err := w.prepareCmd(cc, pipeFileNames[i], cpuset, member)
		if err != nil {
			rt.Error = err
			return
		}
		cs = append(cs, c)
	}
	for i := range cs {
		env, err := w.envPool.Get()
		if err != nil {
			res := make([]Result, 0, len(cs))
			for range cs {
				res = append(res, Result{
					Status: envexec.StatusInternalError,
					Error:  fmt.Sprintf("failed to get environment %v", err),
				})
			}
			return Response{Results: res}
		}
		defer w.envPool.Put(env)
		cs[i].Environment = env
	}
	g := envexec.Group{
		Cmd:          cs,
		Pipes:        pipes,
		NewStoreFile: w.fs.New,
	}
	if idle != nil {
		g.Activity = idle.pipes
	}
	results, err := g.Run(ctx)
	if err != nil {
		rt.Error = err
		return
	}
	rts = make([]Result, 0, len(results))
	for i, result := range results {
		res := w.convertResult(result, rc[i])
		rts = append(rts, res)
	}
	rt.Results = rts
	return
}

func (w *worker) convertResult(result envexec.Result, cmd Cmd) (res Result) {
	res.Status = result.Status
	res.ExitOrder = result.ExitOrder
	res.ExitStatus = result.ExitStatus
	res.Error = result.Error
	res.Time = result.Time
	res.RunTime = result.RunTime
	res.Memory = result.Memory
	res.ProcPeak = result.ProcPeak
	res.FileError = result.FileError
	res.Files = make(map[string]*os.File)
	res.FileIDs = make(map[string]string)

	// Fix TLE due to context cancel
	if res.Status == envexec.StatusTimeLimitExceeded && res.ExitStatus != 0 &&
		res.Time < cmd.CPULimit && res.RunTime < cmd.ClockLimit {
		res.Status = envexec.StatusSignalled
	}

	copyOutCachedSet := make(map[string]bool, len(cmd.CopyOutCached))
	for _, f := range cmd.CopyOutCached {
		copyOutCachedSet[f.Name] = true
	}

	defer func() {
		if res.Status != envexec.StatusFileError {
			return
		}
		for name, f := range result.Files {
			if _, ok := res.Files[name]; ok {
				continue
			}
			if _, ok := res.FileIDs[name]; ok {
				continue
			}
			f.Close()
			os.Remove(f.Name())
		}
	}()

	for name, b := range result.Files {
		if !copyOutCachedSet[name] {
			res.Files[name] = b
			continue
		}
		id, err := w.fs.Add(name, b.Name())
		if err != nil {
			res.Status = envexec.StatusFileError
			res.Error = err.Error()
			return
		}
		res.FileIDs[name] = id
		b.Close()
	}
	return res
}

func (w *worker) prepareCmd(rc Cmd, pipeFileName map[string]bool, cpuset string, idle *idleProcess) (*envexec.Cmd, error) {
	files, err := w.prepareCmdFiles(rc.Files, pipeFileName)
	if err != nil {
		return nil, err
	}
	copyIn, err := w.prepareCopyIn(rc.CopyIn)
	if err != nil {
		return nil, err
	}

	copyOut := make([]envexec.CmdCopyOutFile, 0, len(rc.CopyOut)+len(rc.CopyOutCached))
	for _, fn := range rc.CopyOut {
		if !pipeFileName[fn.Name] {
			copyOut = append(copyOut, fn)
		}
	}
	for _, fn := range rc.CopyOutCached {
		if !pipeFileName[fn.Name] {
			copyOut = append(copyOut, fn)
		}
	}

	wait := &waiter{
		tickInterval:   w.timeLimitTickInterval,
		timeLimit:      rc.CPULimit,
		clockTimeLimit: rc.ClockLimit,
		idle:           idle,
	}

	timeLimit := time.Duration(rc.CPULimit)
	copyOutMax := w.copyOutLimit
	if rc.CopyOutMax > 0 {
		copyOutMax = envexec.Size(rc.CopyOutMax)
	}

	outputLimit := rc.OutputLimit
	if outputLimit == 0 {
		outputLimit = w.outputLimit
	}

	openFileLimit := rc.OpenFileLimit
	if openFileLimit == 0 {
		openFileLimit = w.openFileLimit
	}

	cpusetLimit := rc.CPUSetLimit
	if cpusetLimit == "" {
		cpusetLimit = cpuset
	}

	return &envexec.Cmd{
		Args:              rc.Args,
		Env:               rc.Env,
		Files:             files,
		TTY:               rc.TTY,
		TimeLimit:         timeLimit,
		MemoryLimit:       envexec.Size(rc.MemoryLimit),
		StackLimit:        envexec.Size(rc.StackLimit),
		ExtraMemoryLimit:  w.extraMemoryLimit,
		OutputLimit:       outputLimit,
		ProcLimit:         rc.ProcLimit,
		OpenFileLimit:     openFileLimit,
		CPURateLimit:      rc.CPURateLimit,
		CPUSetLimit:       cpusetLimit,
		DataSegmentLimit:  rc.DataSegmentLimit,
		AddressSpaceLimit: rc.AddressSpaceLimit,
		CopyIn:            copyIn,
		SymLinks:          rc.Symlinks,
		CopyOut:           copyOut,
		CopyOutMax:        copyOutMax,
		CopyOutTruncate:   rc.CopyOutTruncate,
		Waiter:            wait.Wait,
	}, nil
}

func (w *worker) prepareCopyIn(cf map[string]CmdFile) (map[string]envexec.File, error) {
	rt := make(map[string]envexec.File)
	for name, f := range cf {
		if f == nil {
			return nil, fmt.Errorf("nil type cannot be used for copyIn %s", name)
		}
		pcf, err := f.EnvFile(w.fs)
		if err != nil {
			return nil, err
		}
		rt[name] = pcf
	}
	return rt, nil
}

func (w *worker) prepareCmdFiles(files []CmdFile, pipeFileName map[string]bool) ([]envexec.File, error) {
	rt := make([]envexec.File, 0, len(files))
	for _, f := range files {
		if f == nil {
			rt = append(rt, nil)
			continue
		}
		cf, err := f.EnvFile(w.fs)
		if err != nil {
			return nil, err
		}
		rt = append(rt, cf)
		if t, ok := cf.(*envexec.FileCollector); ok {
			pipeFileName[t.Name] = true
		}
	}
	return rt, nil
}

func preparePipeNames(pm []PipeMap, l int) []map[string]bool {
	rt := make([]map[string]bool, l)
	for i := range rt {
		rt[i] = make(map[string]bool)
	}
	for _, p := range pm {
		if (p.Proxy || p.TransferLimit > 0) && p.In.Index >= 0 && p.In.Index < l {
			rt[p.In.Index][p.Name] = true
		}
	}
	return rt
}
