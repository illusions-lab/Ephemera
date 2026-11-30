package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/illusions-lab/Ephemera/internal/backend"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/host"
	"github.com/illusions-lab/Ephemera/internal/orders"
	"github.com/illusions-lab/Ephemera/internal/status"
)

type Options struct {
	ConfigPath, CacheDir, KeyPath, StatusSocket, StateDir string
	ImageChannelFile                                      string
	ActivationID                                          string
	Create, Claim                                         bool
	LinuxInstall                                          bool
}

func Run(ctx context.Context, opts Options, logger *slog.Logger) error {
	return run(ctx, opts, logger, backend.BuildImage, orders.Listen)
}
func run(ctx context.Context, opts Options, logger *slog.Logger, prepare backend.ImageBuilder, listen listenFunc) error {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		_ = reportHealth(logger, "Degraded", "Starting")
		return err
	}
	return supervise(ctx, opts, cfg, logger, prepare, listen)
}

type poolRuntime struct {
	store       instanceStore
	backendRoot string
	group       *control.Group
	hostBudget  *hostBudget
	hold        func() bool
	publish     func(status.Snapshot) error
	isolated    bool
}

func runPool(ctx context.Context, opts Options, pool config.PoolConfig, runtimePool poolRuntime, logger *slog.Logger,
	prepare backend.ImageBuilder, listen listenFunc,
) (result error) {
	cfg := pool.Config
	current := status.Snapshot{ActivationID: opts.ActivationID, Phase: "Starting", GitHub: "pending", Intake: "observing"}
	if opts.Claim {
		current.Intake = "test-claim"
	}
	publish := func() error { return runtimePool.publish(current) }
	report := func(phase string) error {
		current.Phase = phase
		return publish()
	}
	defer func() {
		state := "Stopping"
		if ctx.Err() != nil && errors.Is(result, ctx.Err()) {
			result = nil
		}
		if result != nil {
			state = "Degraded"
			current.FailedPhase = current.Phase
			if current.Phase == "Connecting" || current.Phase == "Healthy" {
				current.GitHub = "disconnected"
			}
			if current.Phase == "Healthy" {
				current.FailedPhase = "Polling"
			}
		}
		if current.Phase == state {
			return
		}
		current.Phase = state
		if err := publish(); err != nil {
			logger.Warn("Could not report pool health", "state", state, "error", err)
		}
	}()
	current.Scope, current.ScaleSet = cfg.GitHub.ScopeURL, cfg.GitHub.ScaleSetName
	current.MaxConcurrent = cfg.Runner.MaxConcurrent
	current.Backend = cfg.VM.Backend
	if cfg.Runner.Execute && opts.Claim {
		return errors.New("runner.execute cannot be combined with --claim")
	}
	root := string(runtimePool.store)
	if cfg.Runner.Execute {
		current.Intake = "executing"
	}
	selected, err := backend.Select(cfg, runtimePool.backendRoot, opts.CacheDir, logger, prepare, opts.Claim)
	if err != nil {
		return err
	}
	current.ImageSource = selected.Recipe.ImageRef
	if current.ImageSource == "" {
		current.ImageSource = selected.Recipe.Profile
	}
	if err := report("Starting"); err != nil {
		return err
	}
	keyPath := opts.KeyPath
	if keyPath == "" {
		keyPath = host.DaemonKeyPath()
	}
	key, err := config.ReadKey(keyPath)
	if err != nil {
		return fmt.Errorf("load GitHub App credential: %w", err)
	}
	owner, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("determine session owner: %w", err)
	}
	prepareCurrent := func() (string, func() error, error) {
		if cfg.Runner.Execute {
			current.Instances = &status.Instances{}
		}
		if err := report("PreparingImage"); err != nil {
			return "", nil, err
		}
		id, check, err := selected.PrepareImage(ctx)
		if err == nil && cfg.Runner.Execute {
			err = check()
		}
		if err != nil {
			return "", nil, fmt.Errorf("prepare runner image: %w", err)
		}
		current.GitHub = "connecting"
		return id, check, report("Connecting")
	}
	if opts.Claim {
		logger.Warn("Acquiring test jobs without launching runners")
	}
	orderConfig := orders.Config{
		ScopeURL:       cfg.GitHub.ScopeURL,
		ScaleSetName:   cfg.GitHub.ScaleSetName,
		RunnerGroup:    cfg.RunnerGroup(),
		Labels:         cfg.ScaleSetLabels(),
		ReplaceLabels:  cfg.GitHub.Labels != nil,
		AppID:          cfg.GitHub.AppID,
		InstallationID: cfg.GitHub.InstallationID,
		PrivateKey:     key,
		MaxConcurrent:  cfg.Runner.MaxConcurrent,
		Owner:          owner,
		Create:         opts.Create && !opts.LinuxInstall,
		Claim:          opts.Claim,
	}
	if cfg.Runner.Execute {
		if err := report("Recovering"); err != nil {
			return err
		}
		runners, err := orders.NewRunners(orderConfig)
		if err != nil {
			return err
		}
		var managedCache []string
		if !runtimePool.isolated && root == host.StateDir() && opts.CacheDir == host.ImageCache() {
			managedCache = append(managedCache, opts.CacheDir)
		}
		updates := newImageUpdates(cfg, root, selected, logger, prepare, opts.ImageChannelFile, managedCache...)
		if opts.CacheDir != "" && filepath.Clean(opts.CacheDir) != host.ImageCache() {
			updates.privatePruneRoot = ""
		}
		if opts.LinuxInstall {
			updates.pruneGuard = func() error {
				draft, err := config.Load(host.ConfigPath())
				if err != nil {
					return fmt.Errorf("check saved configuration before cleanup: %w", err)
				}
				if draft.VM.ImageCacheDir != "" {
					return errors.New("saved configuration uses a custom image cache")
				}
				return nil
			}
		}
		if runtime.GOOS == "darwin" && opts.ActivationID != "" && runtimePool.backendRoot == host.StateDir() && cfg.VM.Backend == "tart" {
			updates.manualSource = selected.Recipe.ImageRef
		}
		if runtimePool.isolated {
			updates.prune, updates.pruneOnPressure = nil, false
			updates.manualSource = ""
		}
		orderConfig.IntakePaused = runtimePool.hold
		return execute(ctx, cfg, orderConfig, selected.Namespace, runtimePool.store, selected.VM, runners, logger, listen, prepareCurrent,
			poolExecution{
				group: runtimePool.group, poolID: pool.ID, hostBudget: runtimePool.hostBudget, images: updates,
				reportImage: func(id string) {
					if id != "" && cfg.VM.Backend == "qemu" {
						id = filepath.Base(filepath.Dir(id))
					}
					current.ImageID = id
				},
			},
			func(connected, recovering, stopping bool, update orders.Update, counts status.Instances) error {
				current.Instances = &counts
				current.ImageUpdate = updates.snapshot()
				current.GitHub = "disconnected"
				if connected {
					current.GitHub = "connected"
				}
				if !update.DemandObservedAt.IsZero() {
					current.Demand = snapshotDemand(update)
					current.RunnerGroup, current.Labels = update.RunnerGroup, update.Labels
				}
				phase := "Connecting"
				switch {
				case stopping:
					phase = "Stopping"
				case recovering:
					phase = "Recovering"
				case connected:
					phase = "Healthy"
				case current.Demand != nil:
					phase = "Reconnecting"
				}
				current.Phase = phase
				if err := publish(); err != nil {
					logger.Warn("Retry service health notification", "phase", phase, "error", err)
				}
				return nil
			}, func(rows []status.Instance) { current.InstanceRows = rows })
	}
	_, checkImage, err := prepareCurrent()
	if err != nil {
		return err
	}
	orderConfig.CheckImage = checkImage
	healthy := false
	return listen(ctx, orderConfig, logger, func(_ context.Context, update orders.Update) error {
		current.Demand = snapshotDemand(update)
		current.RunnerGroup, current.Labels = update.RunnerGroup, update.Labels
		if !healthy {
			if checkImage != nil {
				if err := checkImage(); err != nil {
					return err
				}
			}
			current.GitHub = "connected"
			if err := report("Healthy"); err != nil {
				return err
			}
			healthy = true
		}
		if err := publish(); err != nil {
			return err
		}
		logger.Info("Runner demand",
			"available_jobs", update.AvailableJobs,
			"assigned_jobs", update.AssignedJobs,
			"running_jobs", update.RunningJobs,
			"target_runners", update.TargetRunners,
		)
		for _, id := range update.Acquired {
			logger.Info("Job acquired", "request_id", id)
		}
		for _, job := range update.Assigned {
			logger.Info("Job assigned", "request_id", job.RunnerRequestID)
		}
		for _, job := range update.Started {
			logger.Info("Job started", "request_id", job.RunnerRequestID, "runner", job.RunnerName)
		}
		for _, job := range update.Completed {
			logger.Info("Job completed", "request_id", job.RunnerRequestID, "runner", job.RunnerName, "result", job.Result)
		}
		return nil
	})
}

func snapshotDemand(update orders.Update) *status.Demand {
	return &status.Demand{
		Available: update.AvailableJobs, Assigned: update.AssignedJobs, Running: update.RunningJobs,
		TargetRunners: update.TargetRunners, UpdatedAt: update.DemandObservedAt,
	}
}
