package orders

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/actions/scaleset"
)

type RoutingChange struct {
	ID            int
	Before, After []scaleset.Label
}

// PlanRouting snapshots the labels of an existing set. Bootstrap creates a
// name-only set so the candidate can open a session before publishing labels.
func PlanRouting(ctx context.Context, cfg Config) (RoutingChange, error) {
	client, err := newGitHubClient(cfg, scaleset.SystemInfo{System: "ephemera", Subsystem: "config"}, scaleset.WithRetryMax(-1))
	if err != nil {
		return RoutingChange{}, err
	}
	set, err := lookupScaleSet(ctx, client, cfg)
	if err != nil {
		return RoutingChange{}, err
	}
	if set == nil {
		bootstrap := cfg
		bootstrap.Create = true
		bootstrap.CreateMissingOnly = true
		bootstrap.Labels = nil
		bootstrap.ReplaceLabels = false
		set, err = findScaleSet(ctx, client, bootstrap)
		if err != nil {
			return RoutingChange{}, err
		}
	}
	after, _ := scaleSetLabels(append([]string{cfg.ScaleSetName}, cfg.Labels...), set.Labels, cfg.ReplaceLabels)
	return RoutingChange{ID: set.ID, Before: set.Labels, After: after}, nil
}

func sameLabels(a, b []scaleset.Label) bool {
	if len(a) != len(b) {
		return false
	}
	labels := make(map[string]bool, len(a))
	for _, label := range a {
		labels[strings.ToLower(label.Name)] = true
	}
	for _, label := range b {
		if !labels[strings.ToLower(label.Name)] {
			return false
		}
	}
	return true
}

func ApplyRouting(ctx context.Context, cfg Config, change RoutingChange, rollback bool) error {
	client, err := newGitHubClient(cfg, scaleset.SystemInfo{System: "ephemera", Subsystem: "config"}, scaleset.WithRetryMax(-1))
	if err != nil {
		return err
	}
	return applyRouting(ctx, client, cfg, change, rollback)
}

func applyRouting(ctx context.Context, client scaleSets, cfg Config, change RoutingChange, rollback bool) error {
	if sameLabels(change.Before, change.After) {
		return nil
	}
	from, to := change.Before, change.After
	if rollback {
		from, to = to, from
	}
	read := func() (*scaleset.RunnerScaleSet, error) {
		set, err := lookupScaleSet(ctx, client, cfg)
		if err != nil {
			return nil, err
		}
		if set == nil || set.ID != change.ID {
			return nil, fmt.Errorf("Scale Set %q changed identity", cfg.ScaleSetName)
		}
		return set, nil
	}
	set, err := read()
	if err != nil {
		return err
	}
	if sameLabels(set.Labels, to) {
		return nil
	}
	if !sameLabels(set.Labels, from) {
		return fmt.Errorf("Scale Set %q labels changed outside this transaction", cfg.ScaleSetName)
	}
	_, writeErr := client.UpdateRunnerScaleSet(ctx, change.ID, &scaleset.RunnerScaleSet{Labels: append([]scaleset.Label{}, to...), RunnerSetting: set.RunnerSetting})
	actual, readErr := read()
	if readErr == nil && sameLabels(actual.Labels, to) {
		return nil
	}
	return fmt.Errorf("Scale Set %q routing could not be verified: %w", cfg.ScaleSetName, errors.Join(writeErr, readErr, errors.New("expected labels were not observed")))
}
