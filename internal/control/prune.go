package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type PruneRequest struct {
	Pool  string
	Token string
}

type PruneCandidate struct {
	Pool, Image    string
	AllocatedBytes uint64
}

type PrunePreview struct {
	Token          string
	Candidates     []PruneCandidate
	AllocatedBytes uint64
}

func NewPrunePreview(candidates []PruneCandidate, evidence string) PrunePreview {
	preview := PrunePreview{Candidates: candidates}
	for _, item := range candidates {
		preview.AllocatedBytes += item.AllocatedBytes
	}
	if len(candidates) != 0 {
		data, _ := json.Marshal(candidates)
		digest := sha256.Sum256(append(data, evidence...))
		preview.Token = hex.EncodeToString(digest[:])
	}
	return preview
}

// ImagePrune previews when token is empty or applies only the confirmed list.
func ImagePrune(ctx context.Context, root, token string) (PrunePreview, error) {
	reply, err := requestImageOperation(ctx, root, Request{Prune: &PruneRequest{Token: token}})
	if err != nil {
		return PrunePreview{}, err
	}
	if reply.Prune == nil {
		return PrunePreview{}, errors.New("daemon did not return an image prune result")
	}
	return *reply.Prune, nil
}

func (g *Group) prune(ctx context.Context, request PruneRequest) Snapshot {
	g.mu.Lock()
	targets := maps.Clone(g.targets)
	g.mu.Unlock()
	poolIDs := slices.Sorted(maps.Keys(targets))
	var entries []PruneCandidate
	var evidence string
	tokens := make(map[string]string, len(targets))
	for _, id := range poolIDs {
		reply := targets[id].operate(ctx, Request{Prune: &PruneRequest{Pool: id}})
		if reply.Error != "" {
			return Snapshot{Error: fmt.Sprintf("pool %s: %s", id, reply.Error)}
		}
		if reply.Prune == nil {
			return Snapshot{Error: fmt.Sprintf("pool %s did not return its prune candidates", id)}
		}
		entries = append(entries, reply.Prune.Candidates...)
		tokens[id] = reply.Prune.Token
		evidence += reply.Prune.Token
	}
	preview := NewPrunePreview(entries, evidence)
	if request.Token == "" {
		return Snapshot{Prune: &preview}
	}
	if preview.Token != request.Token {
		return Snapshot{Error: "image list changed; preview the cleanup again"}
	}
	for _, id := range poolIDs {
		if tokens[id] == "" {
			continue
		}
		reply := targets[id].operate(ctx, Request{Prune: &PruneRequest{Pool: id, Token: tokens[id]}})
		if reply.Error != "" {
			return Snapshot{Error: fmt.Sprintf("pool %s: %s; cleanup may have succeeded for earlier pools", id, reply.Error)}
		}
	}
	return Snapshot{Prune: &preview}
}
