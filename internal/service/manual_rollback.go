package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/imagechannel"
)

func (r *reconciler) serveImageOperation(ctx context.Context, request control.Request) control.Snapshot {
	reply := make(chan control.Snapshot, 1)
	if err := r.send(ctx, runnerEvent{kind: manualImageOperation, operation: request, operationCtx: ctx, drainReply: reply}); err != nil {
		return control.Snapshot{Error: err.Error()}
	}
	select {
	case <-ctx.Done():
		return control.Snapshot{Error: ctx.Err().Error()}
	case snapshot := <-reply:
		return snapshot
	}
}

func (r *reconciler) manualRollback(request control.RollbackRequest) control.Snapshot {
	if r.draining || r.intakePaused != nil && r.intakePaused() {
		return control.Snapshot{Error: "pool is paused or draining"}
	}
	u, current := r.images, r.active.Load()
	if u == nil || u.state.Current == nil || current == nil || u.previous.id == "" || u.previous.id == current.id || u.previous.check == nil {
		return control.Snapshot{Error: "no previous runner image is available for rollback"}
	}
	if err := u.previous.check(); err != nil {
		return control.Snapshot{Error: fmt.Sprintf("verify previous runner image: %v", err)}
	}
	revisions := u.snapshot()
	token := sha256.Sum256([]byte(current.id + "\x00" + u.previous.id + "\x00" + revisions.Current + "\x00" + revisions.Previous))
	preview := &control.RollbackPreview{
		Pool: request.Pool, Current: revisions.Current, Previous: revisions.Previous, Token: hex.EncodeToString(token[:]),
	}
	if request.Token != "" {
		if request.Token != preview.Token {
			return control.Snapshot{Error: "image selection changed; preview the rollback again"}
		}
		if err := r.applyImageRollback(u.state, "requested by operator"); err != nil {
			return control.Snapshot{Error: fmt.Sprintf("save image rollback: %v", err)}
		}
	}
	return control.Snapshot{Rollback: preview}
}

func (r *reconciler) applyImageRollback(next updateState, reason string) error {
	u := r.images
	r.retire(&next, *r.active.Load())
	next.RollbackReason = reason
	next.Rejected = append(append([]imagechannel.Recipe(nil), next.Rejected...), *next.Current)
	next.Current, next.Previous, next.RolledBack, next.Failures = u.previous.recipe, nil, true, 0
	next.FailureImage = ""
	if err := u.save(next); err != nil {
		return err
	}
	r.setImage(u.previous)
	u.previous = u.baseline
	return nil
}
