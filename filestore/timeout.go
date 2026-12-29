package filestore

import (
	"container/heap"
	"os"
	"sync"
	"time"

	"github.com/criyle/go-judge/envexec"
)

var (
	_ FileStore      = &Timeout{}
	_ heap.Interface = &Timeout{}
)

// Timeout is a file system with a maximum TTL
type Timeout struct {
	mu sync.Mutex
	FileStore
	timeout   time.Duration
	files     []timeoutFile
	idToIndex map[string]int
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	wg        sync.WaitGroup
}

type timeoutFile struct {
	id   string
	time time.Time
}

// NewTimeout creates a timeout file system with maximum TTL for a file
func NewTimeout(fs FileStore, timeout time.Duration, checkInterval time.Duration) FileStore {
	t := &Timeout{
		FileStore: fs,
		timeout:   timeout,
		files:     make([]timeoutFile, 0),
		idToIndex: make(map[string]int),
		done:      make(chan struct{}),
	}
	t.wg.Add(1)
	go t.checkTimeoutLoop(checkInterval)
	return t
}

func (t *Timeout) checkTimeoutLoop(interval time.Duration) {
	defer t.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		t.checkTimeoutAndRemove()
		select {
		case <-ticker.C:
		case <-t.done:
			return
		}
	}
}

func (t *Timeout) checkTimeoutAndRemove() {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	for len(t.files) > 0 && t.files[0].time.Add(t.timeout).Before(now) {
		f := t.files[0]
		t.FileStore.Remove(f.id)
		heap.Pop(t)
	}
}

func (t *Timeout) Len() int {
	return len(t.files)
}

func (t *Timeout) Less(i, j int) bool {
	return t.files[i].time.Before(t.files[j].time)
}

func (t *Timeout) Swap(i, j int) {
	t.files[i], t.files[j] = t.files[j], t.files[i]
	t.idToIndex[t.files[i].id] = i
	t.idToIndex[t.files[j].id] = j
}

func (t *Timeout) Push(x any) {
	e := x.(timeoutFile)
	t.files = append(t.files, e)
	t.idToIndex[e.id] = len(t.files) - 1
}

func (t *Timeout) Pop() any {
	e := t.files[len(t.files)-1]
	t.files = t.files[:len(t.files)-1]
	delete(t.idToIndex, e.id)
	return e
}

func (t *Timeout) Add(name, path string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	id, err := t.FileStore.Add(name, path)
	if err != nil {
		return "", err
	}
	if i, ok := t.idToIndex[id]; ok {
		t.files[i].time = time.Now()
		heap.Fix(t, i)
	} else {
		heap.Push(t, timeoutFile{id, time.Now()})
	}
	return id, nil
}

func (t *Timeout) Remove(id string) bool {
	success := t.FileStore.Remove(id)

	t.mu.Lock()
	defer t.mu.Unlock()

	index, ok := t.idToIndex[id]
	if !ok {
		return success
	}
	heap.Remove(t, index)
	return success
}

func (t *Timeout) Get(id string) (string, envexec.File) {
	name, file := t.FileStore.Get(id)

	t.mu.Lock()
	defer t.mu.Unlock()

	index, ok := t.idToIndex[id]
	if !ok {
		return name, file
	}
	t.files[index].time = time.Now()
	heap.Fix(t, index)

	return name, file
}

func (t *Timeout) New() (*os.File, error) {
	return t.FileStore.New()
}

func (t *Timeout) Close() error {
	t.closeOnce.Do(func() {
		close(t.done)
		t.wg.Wait()
		t.closeErr = t.FileStore.Close()
	})
	return t.closeErr
}
