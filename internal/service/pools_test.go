package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/image"
	"github.com/illusions-lab/Ephemera/internal/imagechannel"
	"github.com/illusions-lab/Ephemera/internal/orders"
	"github.com/illusions-lab/Ephemera/internal/status"
	"github.com/illusions-lab/Ephemera/internal/vm"
	"go.yaml.in/yaml/v3"
)

func TestPoolStatusWaitsForAllWorkers(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	ctx := t.Context()
	logger := slog.New(slog.DiscardHandler)
	state := &poolStatus{running: []status.Pool{
		{ID: "ubuntu-24", Snapshot: status.Snapshot{Phase: "Starting"}},
		{ID: "ubuntu-26", Snapshot: status.Snapshot{Phase: "Starting"}},
	}}
	first := status.Snapshot{Phase: "Healthy", MaxConcurrent: 1, InstanceRows: []status.Instance{{ID: "first"}}, Instances: &status.Instances{Running: 1}}
	second := status.Snapshot{Phase: "Healthy", MaxConcurrent: 2, InstanceRows: []status.Instance{{ID: "second"}}, Instances: &status.Instances{Waiting: 1}}
	if err := state.publish(ctx, logger, 0, first); err != nil {
		t.Fatal(err)
	}
	if state.ready.Load() {
		t.Fatal("a single ready pool must not allow host intake during activation")
	}
	if err := state.publish(ctx, logger, 1, second); err != nil {
		t.Fatal(err)
	}
	active := state.published.Load()
	if !state.ready.Load() || active.Phase != "Healthy" || active.MaxConcurrent != 3 ||
		active.Instances.Running != 1 || active.Instances.Waiting != 1 || len(active.InstanceRows) != 2 ||
		active.InstanceRows[0].Pool != "ubuntu-24" || active.InstanceRows[1].Pool != "ubuntu-26" {
		t.Fatalf("incorrect aggregate status: %+v", active)
	}
	second.Phase = "Degraded"
	if err := state.publish(ctx, logger, 1, second); err != nil {
		t.Fatal(err)
	}
	active = state.published.Load()
	if !state.ready.Load() || active.Phase != "Degraded" || active.Pools[0].Phase != "Healthy" {
		t.Fatalf("the other worker should remain healthy: %+v", active)
	}
}

func TestPrepareOnlyServiceDoesNotListenForJobs(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	root, err := os.MkdirTemp("", "ephe-pools-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	cfg, err := config.Load("../../configs/ephemera.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pool := cfg.AsRunnerPool()
	pool.PrepareOnly = true
	cfg.RunnerPools = map[string]config.RunnerPool{"ubuntu-24": pool}
	path := filepath.Join(root, "config.yaml")
	body, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	opts := Options{ConfigPath: path, StateDir: root, StatusSocket: filepath.Join(root, "status.sock"), KeyPath: filepath.Join(root, "missing.pem")}
	result := make(chan error, 1)
	connected := make(chan struct{}, 1)
	built := make(chan struct{}, 1)
	go func() {
		result <- run(ctx, opts, slog.New(slog.DiscardHandler),
			func(context.Context, string, image.Config, *slog.Logger) (string, func() error, error) {
				built <- struct{}{}
				return "", nil, nil
			},
			func(context.Context, orders.Config, *slog.Logger, func(context.Context, orders.Update) error) error {
				connected <- struct{}{}
				return nil
			})
	}()
	for {
		snapshot, err := status.Read(ctx, opts.StatusSocket)
		if err == nil {
			if snapshot.Phase != "Healthy" || snapshot.Intake != "prepare-only" || len(snapshot.Pools) != 1 || snapshot.Pools[0].Intake != "prepare-only" {
				t.Fatalf("unexpected prepare-only status: %+v", snapshot)
			}
			break
		}
		select {
		case err := <-result:
			t.Fatalf("daemon exited before serving prepare-only status: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if len(connected) != 0 || len(built) != 0 {
		t.Fatal("prepare-only daemon tried to connect or rebuild a prepared image")
	}
}

func TestHostBudgetAccountsForOtherPoolStarts(t *testing.T) {
	path := t.TempDir()
	free, err := availableDiskBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &hostBudget{}
	a := &poolBudget{host: h, path: path, disk: free * 3 / 4}
	b := &poolBudget{host: h, path: path, disk: free * 3 / 4}
	release, why := a.reserve()
	if release == nil {
		t.Fatal(why)
	}
	if next, _ := b.reserve(); next != nil {
		next()
		release()
		t.Fatal("another pool spent already reserved disk space")
	}
	release()
	next, why := b.reserve()
	if next == nil {
		t.Fatal(why)
	}
	next()
}

func TestManualImageRollbackRevalidatesAndKeepsRunningVM(t *testing.T) {
	selected := &imagechannel.Recipe{Revision: 2}
	valid := true
	prior := preparedImage{id: "previous", check: func() error {
		if !valid {
			return os.ErrNotExist
		}
		return nil
	}}
	r := &reconciler{
		images: &imageUpdates{
			path: filepath.Join(t.TempDir(), "state.json"), logger: slog.New(slog.DiscardHandler),
			state: updateState{Current: selected, Highest: 2}, previous: prior, baseline: prior,
		},
		instances: map[string]*instanceState{"job": {Instance: vm.Instance{Image: "active"}, phase: running}},
	}
	r.setImage(preparedImage{id: "active", recipe: selected})
	request := control.RollbackRequest{Pool: "ubuntu"}
	preview := r.manualRollback(request)
	if preview.Error != "" || preview.Rollback == nil || preview.Rollback.Current != "2" || preview.Rollback.Previous != "bundled" {
		t.Fatalf("unexpected rollback preview: %+v", preview)
	}
	request.Token = preview.Rollback.Token
	valid = false
	if result := r.manualRollback(request); result.Error == "" || r.template.Image != "active" {
		t.Fatalf("rollback allowed without a valid image: %+v", result)
	}
	valid = true
	if result := r.manualRollback(request); result.Error != "" || r.template.Image != "previous" {
		t.Fatalf("valid rollback failed: %+v", result)
	}
	if r.instances["job"].Image != "active" || !r.images.state.RolledBack || len(r.images.state.Rejected) != 1 {
		t.Fatalf("rollback did not preserve live VM or persist revision state: %+v", r.images.state)
	}
	if result := r.manualRollback(request); result.Error == "" {
		t.Fatal("stale rollback token must not roll back a second time")
	}
}

func TestManualPruneOnlyDeletesConfirmedPrivateRetiredImages(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "image-channel", "cache")
	fixture := func(name string, invalid bool) string {
		t.Helper()
		dir := filepath.Join(cache, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data := []byte("verified image")
		digest := sha256.Sum256(data)
		if invalid {
			data = []byte("damaged image")
		}
		disk := filepath.Join(dir, "image.qcow2")
		if err := os.WriteFile(disk, data, 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), fmt.Appendf(nil, `{"sha256":"%x"}`, digest), 0400); err != nil {
			t.Fatal(err)
		}
		key, _, _ := strings.Cut(name, ".repair-")
		if err := os.WriteFile(filepath.Join(cache, key+".lock"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		return disk
	}
	safe := fixture("safe", false)
	active := fixture("active", false)
	busy := fixture("busy", false)
	previous := fixture("previous", false)
	invalid := fixture("invalid", true)
	indexed := fixture("indexed.repair-1", false)
	if err := os.Symlink("indexed.repair-1", filepath.Join(cache, "indexed.active")); err != nil {
		t.Fatal(err)
	}
	r := &reconciler{images: &imageUpdates{
		path: filepath.Join(root, "state.json"), logger: slog.New(slog.DiscardHandler), privatePruneRoot: cache,
		managed:  func(string) bool { return true },
		previous: preparedImage{id: previous},
		state:    updateState{Retired: []string{safe, active, busy, previous, invalid, indexed}},
	}, instances: map[string]*instanceState{"job": {Instance: vm.Instance{Image: busy}}}}
	r.setImage(preparedImage{id: active})
	request := control.PruneRequest{Pool: "ubuntu"}
	preview := r.manualPrune(t.Context(), request)
	if preview.Error != "" || preview.Prune == nil || len(preview.Prune.Candidates) != 1 || preview.Prune.Candidates[0].Image != "safe" {
		t.Fatalf("unexpected prune preview: %+v", preview)
	}
	request.Token = "stale"
	if result := r.manualPrune(t.Context(), request); result.Error == "" {
		t.Fatal("expected stale token rejection")
	}
	if _, err := os.Stat(safe); err != nil {
		t.Fatal(err)
	}
	request.Token = preview.Prune.Token
	if result := r.manualPrune(t.Context(), request); result.Error != "" {
		t.Fatalf("confirmed prune failed: %s", result.Error)
	}
	if _, err := os.Stat(safe); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmed artifact was not removed: %v", err)
	}
	for _, disk := range []string{active, busy, previous, invalid, indexed} {
		if _, err := os.Stat(disk); err != nil {
			t.Fatalf("protected image was removed: %v", err)
		}
	}
}
