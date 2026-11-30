package control

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestGroupDrainPreservesDistinctPoolIdentities(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	g := &Group{}
	var reported = []Job{
		{Identity: Identity{Instance: "a", Request: 20}},
		{Identity: Identity{Instance: "b", Request: 20}},
	}
	removed := make(chan Identity, len(reported))
	for _, job := range reported {
		release := g.Register(job.Instance, func(ctx context.Context, requests <-chan Request, replies chan<- Snapshot) {
			current := job
			for {
				select {
				case <-ctx.Done():
					return
				case req := <-requests:
					if slices.Contains(req.Abort, job.Identity) {
						removed <- job.Identity
						current = Job{}
					}
					reply := Snapshot{Ready: current.Instance == ""}
					if !reply.Ready {
						reply.Jobs = []Job{current}
					}
					select {
					case <-ctx.Done():
						return
					case replies <- reply:
					}
				}
			}
		}, nil)
		defer release()
	}
	requests, replies := make(chan Request), make(chan Snapshot)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Serve(ctx, requests, replies)
	}()
	exchange := func(request Request) Snapshot {
		t.Helper()
		select {
		case requests <- request:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case reply := <-replies:
			return reply
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return Snapshot{}
		}
	}
	result := exchange(Request{})
	if result.Ready || !g.Paused() || len(result.Jobs) != 2 || result.Jobs[0].Pool != "a" || result.Jobs[1].Pool != "b" {
		t.Fatalf("unexpected host drain probe: %+v", result)
	}
	if result := exchange(Request{View: identities(result.Jobs), Abort: []Identity{reported[1].Identity}}); result.Changed || result.Ready {
		t.Fatalf("unexpected abort reply: %+v", result)
	}
	if got := <-removed; got != reported[1].Identity {
		t.Fatalf("aborted the wrong pool's job: %+v", got)
	}
	result = exchange(Request{})
	if len(result.Jobs) != 1 || result.Jobs[0].Pool != "a" {
		t.Fatalf("wrong pool still running: %+v", result)
	}
	cancel()
	<-done
	if g.Paused() {
		t.Fatal("ended drain lease did not resume host intake")
	}
}
