package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/illusions-lab/Ephemera/internal/backend"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/host"
	"github.com/illusions-lab/Ephemera/internal/status"
)

type poolStatus struct {
	mu                sync.Mutex
	published         atomic.Pointer[status.Snapshot]
	running           []status.Pool
	prepared          []status.Pool
	digest            string
	scope             string
	activation        string
	ready             atomic.Bool
	lastPhase         string
	failedNotifyPhase string
	retryNotifyAt     time.Time
}

func supervise(ctx context.Context, opts Options, cfg config.Config, logger *slog.Logger, prepare backend.ImageBuilder, listen listenFunc) error {
	pools := cfg.ExpandPools()
	if opts.Claim {
		if len(pools) != 1 {
			return errors.New("--claim requires a single observing configuration")
		}
		if pools[0].Config.Runner.Execute {
			return errors.New("runner.execute cannot be combined with --claim")
		}
	}
	root := opts.StateDir
	if root == "" {
		root = host.StateDir()
	}
	// A legacy observer with no sockets historically does not require a writable
	// runtime directory. All installed services take the host state lock.
	rootStore := instanceStore(root)
	if opts.StatusSocket != "" || cfg.RunnerPools != nil || cfg.Runner.Execute {
		store, closeStore, err := openInstances(root)
		if err != nil {
			return err
		}
		defer closeStore()
		rootStore = store
	}
	stores := make([]instanceStore, len(pools))
	activeDirectories := make(map[string]bool, len(pools))
	for i, pool := range pools {
		if pool.ID == "default" {
			stores[i] = rootStore
			if pool.Config.Runner.Execute {
				activeDirectories[root] = true
			}
			continue
		}
		path := filepath.Join(root, "pools", pool.ID)
		if pool.Config.VM.DataDir != cfg.VM.DataDir {
			if err := preparePrivatePoolData(cfg.VM.DataDir, pool.Config.VM.DataDir); err != nil {
				return fmt.Errorf("prepare data storage for pool %s: %w", pool.ID, err)
			}
		}
		store, unlock, err := openInstances(path)
		if err != nil {
			return fmt.Errorf("open pool %s: %w", pool.ID, err)
		}
		defer unlock()
		stores[i], activeDirectories[path] = store, true
	}
	if cfg.RunnerPools != nil {
		if err := checkDormantInstances(root, activeDirectories); err != nil {
			return err
		}
	}

	digest, err := config.Digest(cfg)
	if err != nil {
		return err
	}
	state := &poolStatus{digest: digest, scope: cfg.GitHub.ScopeURL, activation: opts.ActivationID}
	for _, pool := range pools {
		state.running = append(state.running, initialPoolStatus(pool.ID, pool.Config, opts.Claim))
	}
	for id, pool := range cfg.RunnerPools {
		if pool.PrepareOnly {
			state.prepared = append(state.prepared, status.Pool{ID: id, Image: pool.Image, Arch: pool.Arch,
				Snapshot: status.Snapshot{Phase: "Idle", Intake: "prepare-only", Backend: cfg.VM.Backend}})
		}
	}
	slices.SortFunc(state.prepared, func(a, b status.Pool) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	initial := state.snapshot(ctx)
	state.published.Store(&initial)

	if opts.StatusSocket != "" {
		closeStatus, err := host.ListenStatus(opts.StatusSocket, root, func() status.Snapshot { return *state.published.Load() })
		if err != nil {
			return err
		}
		defer closeStatus()
	}
	group := &control.Group{}
	if !opts.Claim && (opts.StatusSocket != "" || cfg.RunnerPools != nil || cfg.Runner.Execute) {
		closeControl, err := control.Listen(ctx, root, group.Serve)
		if err != nil {
			return err
		}
		defer closeControl()
	}
	if len(pools) == 0 {
		if err := state.publish(ctx, logger, -1, status.Snapshot{}); err != nil {
			return err
		}
		<-ctx.Done()
		return state.publish(ctx, logger, -1, status.Snapshot{})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	budget := &hostBudget{}
	hold := func() bool {
		if !state.ready.Load() || group.Paused() {
			return true
		}
		if !opts.LinuxInstall {
			return false
		}
		_, err := os.Stat("/opt/ephemera/transaction/hold-intake")
		return !errors.Is(err, os.ErrNotExist)
	}
	results := make(chan error, len(pools))
	for i, pool := range pools {
		backendRoot := string(stores[i])
		if pool.Config.VM.Backend == "tart" {
			backendRoot = root
		}
		runtimePool := poolRuntime{store: stores[i], backendRoot: backendRoot, group: group, hostBudget: budget, hold: hold,
			isolated: cfg.RunnerPools != nil,
			publish:  func(snapshot status.Snapshot) error { return state.publish(ctx, logger, i, snapshot) }}
		go func() {
			poolLogger := logger.With("pool", pool.ID)
			for {
				err := runPool(ctx, opts, pool, runtimePool, poolLogger, prepare, listen)
				if ctx.Err() != nil || !state.ready.Load() || !pool.Config.Runner.Execute || len(pools) == 1 {
					if err != nil {
						err = fmt.Errorf("pool %s: %w", pool.ID, err)
					}
					results <- err
					return
				}
				poolLogger.Warn("Restarting pool after worker stopped", "error", err)
				timer := time.NewTimer(5 * time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					results <- nil
					return
				case <-timer.C:
				}
			}
		}()
	}
	var firstErr error
	for range pools {
		if err := <-results; err != nil && firstErr == nil {
			firstErr = err
			cancel()
		}
	}
	return firstErr
}

// The configured base must already be private. The supervisor creates only
// the pool subdirectories within it, and never follows a symlink in that suffix.
func preparePrivatePoolData(base, path string) error {
	info, err := os.Lstat(base)
	if err != nil {
		return fmt.Errorf("open configured VM storage %s: %w", base, err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return fmt.Errorf("configured VM storage %s must be a private directory (0700)", base)
	}
	for _, dir := range []string{filepath.Dir(path), path} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm() != 0700 {
			return fmt.Errorf("pool VM storage %s must be a private directory (0700)", dir)
		}
	}
	return nil
}

func checkDormantInstances(root string, active map[string]bool) error {
	dirs := []string{root}
	children, err := os.ReadDir(filepath.Join(root, "pools"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, child := range children {
		if child.IsDir() {
			dirs = append(dirs, filepath.Join(root, "pools", child.Name()))
		}
	}
	for _, dir := range dirs {
		if active[dir] {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) == ".json" {
				return fmt.Errorf("instance record %s has no active pool; restore its original pool to finish recovery", filepath.Join(dir, entry.Name()))
			}
		}
	}
	return nil
}

func initialPoolStatus(id string, cfg config.Config, claim bool) status.Pool {
	intake := "observing"
	if claim {
		intake = "test-claim"
	} else if cfg.Runner.Execute {
		intake = "executing"
	}
	return status.Pool{ID: id, Image: cfg.VM.Image, Arch: cfg.VM.Arch,
		Snapshot: status.Snapshot{Phase: "Starting", GitHub: "pending", Intake: intake,
			Scope: cfg.GitHub.ScopeURL, ScaleSet: cfg.GitHub.ScaleSetName, Backend: cfg.VM.Backend, MaxConcurrent: cfg.Runner.MaxConcurrent}}
}

func (p *poolStatus) publish(ctx context.Context, logger *slog.Logger, i int, worker status.Snapshot) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i >= 0 {
		worker.InstanceRows = slices.Clone(worker.InstanceRows)
		for row := range worker.InstanceRows {
			worker.InstanceRows[row].Pool = p.running[i].ID
		}
		p.running[i].Snapshot = worker
	}
	snapshot := p.snapshot(ctx)
	p.published.Store(&snapshot)
	if p.lastPhase == snapshot.Phase || (p.failedNotifyPhase == snapshot.Phase && time.Now().Before(p.retryNotifyAt)) {
		return nil
	}
	if err := reportHealth(logger, snapshot.Phase, snapshot.FailedPhase); err != nil {
		p.failedNotifyPhase, p.retryNotifyAt = snapshot.Phase, time.Now().Add(5*time.Second)
		return err
	}
	p.failedNotifyPhase = ""
	p.lastPhase = snapshot.Phase
	if snapshot.Phase == "Healthy" {
		p.ready.Store(true)
	}
	return nil
}

func (p *poolStatus) snapshot(ctx context.Context) status.Snapshot {
	out := status.Snapshot{Phase: "Healthy", GitHub: "connected", Intake: "executing", Scope: p.scope}
	switch len(p.running) {
	case 0:
		out.Intake, out.GitHub = "prepare-only", "unused"
		if ctx.Err() != nil {
			out.Phase = "Stopping"
		}
	case 1:
		out = p.running[0].Snapshot
	default:
		counts := &status.Instances{}
		for _, pool := range p.running {
			out.InstanceRows = append(out.InstanceRows, pool.InstanceRows...)
			out.MaxConcurrent += pool.MaxConcurrent
			if pool.Phase != "Healthy" && out.Phase == "Healthy" {
				out.Phase, out.FailedPhase = pool.Phase, pool.FailedPhase
			}
			if i := pool.Instances; i != nil {
				counts.Starting += i.Starting
				counts.Waiting += i.Waiting
				counts.Running += i.Running
				counts.Reclaiming += i.Reclaiming
				counts.PendingDeregistration += i.PendingDeregistration
				counts.Draining = counts.Draining || i.Draining
			}
		}
		out.Instances = counts
		switch {
		case ctx.Err() != nil:
			out.Phase = "Stopping"
		case p.ready.Load() && out.Phase != "Healthy":
			out.Phase, out.GitHub = "Degraded", "partial"
		case out.Phase != "Healthy":
			out.GitHub = "pending"
		}
	}
	out.ConfigDigest, out.ActivationID = p.digest, p.activation
	out.Pools = append(slices.Clone(p.running), p.prepared...)
	return out
}
