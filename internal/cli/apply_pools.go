package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/actions/scaleset"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/orders"
)

func checkPoolRoutingNames(ctx context.Context, cfg config.Config, key []byte) error {
	for label, id := range cfg.DefaultRoutes() {
		pool := cfg.RunnerPools[id]
		samePoolName := strings.EqualFold(pool.ScaleSetName, label)
		route := runnerRouting(cfg.ProjectPool(pool), key)
		route.ScaleSetName, route.Labels = label, nil
		found, err := orders.ProbeScaleSet(ctx, route)
		if err != nil {
			return fmt.Errorf("check reserved routing name %q: %w", label, err)
		}
		if found && samePoolName && alreadyOwnsScaleSet(cfg, id, pool) {
			continue
		}
		if found {
			return fmt.Errorf("routing name %q is an existing Scale Set name and cannot move to pool %s; release the name in GitHub before applying", label, id)
		}
	}
	return nil
}

func alreadyOwnsScaleSet(cfg config.Config, id string, candidate config.RunnerPool) bool {
	active, err := config.Load("/etc/ephemera/active/config.yaml")
	if err != nil || active.GitHub.ScopeURL != cfg.GitHub.ScopeURL || active.RunnerGroup() != cfg.RunnerGroup() {
		return false
	}
	for _, pool := range active.ExpandPools() {
		if pool.ID == id && strings.EqualFold(pool.Config.GitHub.ScaleSetName, candidate.ScaleSetName) &&
			pool.Config.VM.Image == candidate.Image && pool.Config.VM.Arch == candidate.Arch {
			return true
		}
	}
	return false
}

type poolRoutingRecord struct {
	Pool   config.RunnerPool
	Change orders.RoutingChange
}

func runPoolRoutingStep(ctx context.Context, operation, dir string, cfg config.Config, key []byte) error {
	path := filepath.Join(dir, "pool-routing.json")
	var records []poolRoutingRecord
	if operation == "plan-routing" {
		if err := checkPoolRoutingNames(ctx, cfg, key); err != nil {
			return err
		}
		routes := cfg.DefaultRoutes()
		active, err := config.Load("/etc/ephemera/active/config.yaml")
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		oldRoutes := active.DefaultRoutes()
		var removals, additions []poolRoutingRecord
		seen := make(map[string]bool)
		for _, pool := range cfg.ExpandPools() {
			p := cfg.RunnerPools[pool.ID]
			seen[strings.ToLower(p.ScaleSetName)] = true
			routing := runnerRouting(pool.Config, key)
			routing.ReplaceLabels = false
			change, err := orders.PlanRouting(ctx, routing)
			if err != nil {
				return fmt.Errorf("plan route %s: %w", pool.ID, err)
			}
			moved := false
			change.After = slices.DeleteFunc(change.After, func(label scaleset.Label) bool {
				name := strings.ToLower(label.Name)
				owner, managed := routes[name]
				if !managed {
					_, managed = oldRoutes[name]
				}
				if managed && owner != pool.ID {
					moved = true
					return true
				}
				return false
			})
			record := poolRoutingRecord{Pool: p, Change: change}
			if moved {
				removals = append(removals, record)
			} else {
				additions = append(additions, record)
			}
		}
		if active.GitHub.ScopeURL == cfg.GitHub.ScopeURL && active.RunnerGroup() == cfg.RunnerGroup() {
			for alias, id := range oldRoutes {
				p := active.RunnerPools[id]
				if seen[strings.ToLower(p.ScaleSetName)] || strings.EqualFold(p.ScaleSetName, alias) {
					continue
				}
				route := runnerRouting(cfg.ProjectPool(p), key)
				route.Labels = nil
				found, err := orders.ProbeScaleSet(ctx, route)
				if err != nil {
					return err
				}
				if !found {
					continue
				}
				change, err := orders.PlanRouting(ctx, route)
				if err != nil {
					return err
				}
				change.After = slices.DeleteFunc(change.After, func(label scaleset.Label) bool { return strings.EqualFold(label.Name, alias) })
				removals = append(removals, poolRoutingRecord{Pool: p, Change: change})
			}
		}
		records = append(removals, additions...)
		data, err := json.Marshal(records)
		if err != nil {
			return err
		}
		return os.WriteFile(path, data, 0600)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &records); err != nil {
		return err
	}
	restore := operation == "restore-routing"
	if restore {
		slices.Reverse(records)
	}
	for _, record := range records {
		if err := orders.ApplyRouting(ctx, runnerRouting(cfg.ProjectPool(record.Pool), key), record.Change, restore); err != nil {
			return err
		}
	}
	return nil
}
