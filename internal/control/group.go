package control

import (
	"context"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
)

// Handler serves one drain lease for a runner pool.
type Handler func(context.Context, <-chan Request, chan<- Snapshot)

// Group coordinates a single host drain lease across the current pool workers.
type Group struct {
	mu      sync.Mutex
	paused  atomic.Bool
	targets map[string]*target
}

type target struct {
	handler   Handler
	operation func(context.Context, Request) Snapshot
	done      chan struct{}
}

func (g *Group) Paused() bool { return g.paused.Load() }

func (g *Group) Register(id string, handler Handler, operation func(context.Context, Request) Snapshot) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.targets == nil {
		g.targets = make(map[string]*target)
	}
	t := &target{handler: handler, operation: operation, done: make(chan struct{})}
	g.targets[id] = t
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		close(t.done)
		if g.targets[id] == t {
			delete(g.targets, id)
		}
	}
}

type poolLease struct {
	target   *target
	requests chan Request
	replies  chan Snapshot
	stop     context.CancelFunc
	finished chan struct{}
}

func (l poolLease) exchange(ctx context.Context, req Request) (Snapshot, bool) {
	select {
	case <-ctx.Done():
		return Snapshot{}, false
	case <-l.target.done:
		return Snapshot{}, false
	case l.requests <- req:
	}
	select {
	case <-ctx.Done():
		return Snapshot{}, false
	case <-l.target.done:
		return Snapshot{}, false
	case snapshot := <-l.replies:
		return snapshot, true
	}
}

func (g *Group) Serve(ctx context.Context, requests <-chan Request, replies chan<- Snapshot) {
	draining := false
	defer g.paused.Store(false)
	leases := make(map[string]poolLease)
	defer func() {
		for _, lease := range leases {
			lease.stop()
		}
		for _, lease := range leases {
			<-lease.finished
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			var snapshot Snapshot
			if request.Rollback != nil || request.Prune != nil {
				if draining || len(request.View) != 0 || len(request.Abort) != 0 {
					snapshot.Error = "image operations require a separate control lease"
				} else if request.Rollback != nil && request.Prune != nil {
					snapshot.Error = "send one image operation at a time"
				} else if request.Rollback != nil {
					g.mu.Lock()
					t := g.targets[request.Rollback.Pool]
					g.mu.Unlock()
					snapshot = t.operate(ctx, request)
				} else {
					snapshot = g.prune(ctx, *request.Prune)
				}
			} else {
				draining = true
				g.paused.Store(true)
				g.syncLeases(ctx, leases)
				snapshot = aggregate(ctx, request, leases)
			}
			select {
			case <-ctx.Done():
				return
			case replies <- snapshot:
			}
		}
	}
}

func (g *Group) syncLeases(ctx context.Context, leases map[string]poolLease) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, lease := range leases {
		if g.targets[id] != lease.target {
			lease.stop()
			delete(leases, id)
		}
	}
	for id, t := range g.targets {
		if _, ok := leases[id]; ok {
			continue
		}
		leaseCtx, stop := context.WithCancel(ctx)
		lease := poolLease{target: t, requests: make(chan Request), replies: make(chan Snapshot), stop: stop, finished: make(chan struct{})}
		leases[id] = lease
		go func() {
			defer close(lease.finished)
			t.handler(leaseCtx, lease.requests, lease.replies)
		}()
	}
}

func aggregate(ctx context.Context, request Request, leases map[string]poolLease) Snapshot {
	result := Snapshot{Ready: true}
	all := make(map[string]Snapshot, len(leases))
	for id, lease := range leases {
		snapshot, ok := lease.exchange(ctx, Request{})
		if !ok {
			result.Pending, result.Ready = true, false
			continue
		}
		for i := range snapshot.Jobs {
			snapshot.Jobs[i].Pool = id
		}
		all[id] = snapshot
		result.Jobs = append(result.Jobs, snapshot.Jobs...)
		result.Pending = result.Pending || snapshot.Pending
		result.Ready = result.Ready && snapshot.Ready
	}
	sort.Slice(result.Jobs, func(i, j int) bool { return result.Jobs[i].Instance < result.Jobs[j].Instance })
	if len(request.Abort) == 0 {
		return result
	}
	view := identities(result.Jobs)
	if result.Pending || !slices.Equal(view, request.View) {
		result.Changed = true
		return result
	}
	for _, id := range request.Abort {
		if id.Request <= 0 || !slices.Contains(view, id) {
			result.Changed = true
			return result
		}
	}
	for id, snapshot := range all {
		localView := identities(snapshot.Jobs)
		var abort []Identity
		for _, item := range request.Abort {
			if slices.Contains(localView, item) {
				abort = append(abort, item)
			}
		}
		if len(abort) == 0 {
			continue
		}
		reply, ok := leases[id].exchange(ctx, Request{View: localView, Abort: abort})
		result.Changed = result.Changed || !ok || reply.Changed
		result.Ready = false
	}
	return result
}

func (t *target) operate(ctx context.Context, request Request) Snapshot {
	if t == nil || t.operation == nil {
		return Snapshot{Error: "pool is not running or does not support this image operation"}
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-t.done:
			cancel()
		case <-finished:
		}
	}()
	return t.operation(requestCtx, request)
}
