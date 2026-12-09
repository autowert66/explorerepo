package mcpserver

import (
	"context"
	"errors"
	"runtime"
	"runtime/metrics"
	"sync"
	"time"
)

// errMemory is the cause recorded on a call the watchdog cancels.
var errMemory = errors.New("memory limit exceeded")

// errShutdown is the cause recorded on calls cancelled by Server.Shutdown.
var errShutdown = errors.New("server shutting down")

// inflight tracks running calls so the watchdog can cancel one.
type inflight struct {
	mu   sync.Mutex
	seq  uint64
	live map[uint64]context.CancelCauseFunc
}

func (f *inflight) add(cancel context.CancelCauseFunc) (done func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live == nil {
		f.live = map[uint64]context.CancelCauseFunc{}
	}
	f.seq++
	id := f.seq
	f.live[id] = cancel
	return func() {
		f.mu.Lock()
		delete(f.live, id)
		f.mu.Unlock()
	}
}

// cancelNewest cancels the most recently started call, which is the likeliest
// to have caused growth, and reports whether there was one.
func (f *inflight) cancelNewest(cause error) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	var newest uint64
	for id := range f.live {
		newest = max(newest, id)
	}
	if newest == 0 {
		return false
	}
	f.live[newest](cause)
	delete(f.live, newest)
	return true
}

// heapBytes is the memory held by Go heap objects, live or not yet swept.
func heapBytes() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}

// WatchMemory runs until ctx ends. Whenever the heap exceeds limit bytes
// (after a collection, so garbage does not count) it cancels the newest
// running call with a "memory limit exceeded" error, repeating until the heap
// is back under the limit or no call is left. A script can grow a string
// geometrically, so this bounds memory only approximately: the heap may
// overshoot by up to one allocation before the next check.
func (s *Server) WatchMemory(ctx context.Context, limit uint64) {
	s.watchMemory(ctx, limit, 50*time.Millisecond, heapBytes)
}

func (s *Server) watchMemory(ctx context.Context, limit uint64, tick time.Duration, heap func() uint64) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for heap() > limit {
			runtime.GC()
			if heap() <= limit {
				break
			}
			if !s.calls.cancelNewest(errMemory) {
				break
			}
			s.logf("memory limit exceeded (%d MiB): cancelled the newest call", limit>>20)
			time.Sleep(tick) // let the cancelled call unwind and its memory become garbage
		}
	}
}
