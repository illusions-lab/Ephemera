package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
)

type RollbackRequest struct {
	Pool  string
	Token string
}

type RollbackPreview struct {
	Pool, Current, Previous, Token string
}

// ImageRollback previews when token is empty, otherwise it commits only the
// selection the caller confirmed.
func ImageRollback(ctx context.Context, root, pool, token string) (RollbackPreview, error) {
	reply, err := requestImageOperation(ctx, root, Request{Rollback: &RollbackRequest{Pool: pool, Token: token}})
	if err != nil {
		return RollbackPreview{}, err
	}
	if reply.Rollback == nil {
		return RollbackPreview{}, errors.New("daemon did not return an image rollback result")
	}
	return *reply.Rollback, nil
}

func requestImageOperation(ctx context.Context, root string, operation Request) (Snapshot, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", Path(root))
	if err != nil {
		return Snapshot{}, fmt.Errorf("open daemon control socket: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(operation); err != nil {
		return Snapshot{}, fmt.Errorf("request image operation: %w", err)
	}
	var reply Snapshot
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		return Snapshot{}, fmt.Errorf("read image operation result: %w", err)
	}
	if reply.Error != "" {
		return Snapshot{}, errors.New(reply.Error)
	}
	return reply, nil
}
