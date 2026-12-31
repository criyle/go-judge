package worker

import (
	"context"
	"testing"
	"testing/synctest"
)

type idlePool struct{ EnvironmentPool }

func (idlePool) Destroy() {}

func TestSubmitFIFOAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		order := make(chan string, 4)
		w := New(Config{Parallelism: 1, EnvironmentPool: idlePool{}, ExecObserver: func(r Response) {
			order <- r.RequestID
			if r.RequestID == "first" {
				<-release
			}
		}})
		w.Start()
		defer w.Shutdown()
		results := make(chan Response, 4)
		submit := func(ctx context.Context, id string) {
			go func() {
				results <- w.Submit(ctx, &Request{RequestID: id, Cmd: []Cmd{{CopyIn: map[string]CmdFile{"bad": nil}}}})
			}()
			synctest.Wait()
		}
		ctx, cancel := context.WithCancel(t.Context())
		submit(t.Context(), "first")
		submit(t.Context(), "second")
		submit(ctx, "canceled")
		submit(t.Context(), "third")
		if got := w.Stat(); got != (Stat{Running: 1, Queue: 3}) {
			t.Fatal(got)
		}
		cancel()
		if r := <-results; r.RequestID != "canceled" || r.Error != context.Canceled {
			t.Fatal(r)
		}
		close(release)
		for _, want := range []string{"first", "second", "third"} {
			if got := <-order; got != want {
				t.Fatalf("executed %q, want %q", got, want)
			}
			<-results
		}
		synctest.Wait()
		if len(order) != 0 || w.Stat() != (Stat{}) {
			t.Fatal("unexpected execution or pending work")
		}
	})
}

// The job has finished but the result still belongs to the waiting caller.
func TestCancelAfterStartReturnsResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		w := New(Config{Parallelism: 1, EnvironmentPool: idlePool{}, ExecObserver: func(Response) { <-release }})
		w.Start()
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan Response, 1)
		go func() {
			result <- w.Submit(ctx, &Request{RequestID: "active", Cmd: []Cmd{{CopyIn: map[string]CmdFile{"bad": nil}}}})
		}()
		synctest.Wait()
		if w.Stat().Running != 1 {
			t.Fatal(w.Stat())
		}
		cancel()
		stopped := make(chan struct{})
		go func() { w.Shutdown(); close(stopped) }()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("shutdown returned before active task")
		case <-result:
			t.Fatal("cancellation abandoned active task")
		default:
		}
		close(release)
		r := <-result
		if r.RequestID != "active" || r.Error == nil || r.Error == context.Canceled {
			t.Fatalf("lost execution error: %+v", r)
		}
		<-stopped
	})
}
