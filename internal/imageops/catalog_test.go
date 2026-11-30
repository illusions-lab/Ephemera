package imageops

import (
	"testing"

	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/imageprofile"
)

func TestStagePreservesConfiguredPoolSettings(t *testing.T) {
	host := imageprofile.Host{GOOS: "linux", GOARCH: "amd64"}
	cfg := config.Defaults()
	cfg.GitHub.ScopeURL = "https://github.com/example/repo"
	cfg.GitHub.AppID, cfg.GitHub.InstallationID = 1, 2
	cfg.GitHub.ScaleSetName = "existing-ubuntu"
	cfg.Runner.Execute, cfg.Runner.MaxConcurrent = true, 3
	cfg.VM.Image, cfg.VM.Arch = "ubuntu", "amd64"

	staged, err := Stage(cfg, host, "ubuntu-26.04", true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RunnerPools != nil || staged.RunnerPools["default"].MaxConcurrent != 3 {
		t.Fatalf("staging modified the original or lost its settings: %+v", staged.RunnerPools)
	}
	active := staged.ExpandPools()
	if len(active) != 1 || active[0].ID != "default" {
		t.Fatalf("prepare-only selection incorrectly entered intake: %+v", active)
	}
	resolved, err := Resolve(staged, host, "ubuntu-26.04")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.VM.Image != "ubuntu-26.04" || resolved.Runner.MaxConcurrent != 1 {
		t.Fatalf("resolved wrong pool: %+v", resolved)
	}
	staged, err = Stage(staged, host, "ubuntu-26.04", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := staged.DefaultRoutes()["ephemera-ubuntu-amd64"]; got != "ubuntu-26.04-amd64" {
		t.Fatalf("generic route = %q, want latest enabled pool", got)
	}
}
