package config

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v3"
	"testing"
)

func TestDefaultRouteUsesHighestExecutingVersion(t *testing.T) {
	cfg := Defaults()
	cfg.GitHub.ScopeURL = "https://github.com/example/repo"
	cfg.GitHub.AppID, cfg.GitHub.InstallationID = 1, 2
	older := cfg.AsRunnerPool()
	older.Arch = "amd64"
	older.ScaleSetName = "ephemera-ubuntu-24.04-amd64"
	newer := older
	newer.Image, newer.ScaleSetName = "ubuntu-26.04", "ephemera-ubuntu-26.04-amd64"
	cfg.RunnerPools = map[string]RunnerPool{"old": older, "new": newer}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	label := "ephemera-ubuntu-amd64"
	if got := cfg.DefaultRoutes()[label]; got != "new" {
		t.Fatalf("default pool = %q", got)
	}
	pools := cfg.ExpandPools()
	if len(pools) != 2 || !strings.Contains(strings.Join(pools[0].Config.ScaleSetLabels(), " "), label) {
		t.Fatalf("expected generic label on new pool: %+v", pools)
	}
	older.ScaleSetName = label
	cfg.RunnerPools["old"] = older
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted conflicting legacy name")
	}
	newer.PrepareOnly = true
	cfg.RunnerPools["new"] = newer
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.DefaultRoutes()[label]; got != "old" {
		t.Fatalf("default pool with prepared-only newer image = %q", got)
	}
}

func TestPoolProjectionPreservesLegacyDataDirectory(t *testing.T) {
	cfg := Defaults()
	cfg.VM.DataDir = "/var/lib/ephemera-extra"
	cfg.GitHub.RoutePrefix = "acceptance"
	old := cfg.AsRunnerPool()
	old.Arch = "amd64"
	old.ScaleSetName = "ubuntu-old"
	next := old
	next.Image, next.ScaleSetName = "ubuntu-26.04", "ubuntu-new"
	cfg.RunnerPools = map[string]RunnerPool{"default": old, "ubuntu-26.04-amd64": next}
	pools := cfg.ExpandPools()
	if pools[0].Config.VM.DataDir != cfg.VM.DataDir {
		t.Fatal("legacy pool lost its data directory")
	}
	if got := pools[1].Config.VM.DataDir; got != "/var/lib/ephemera-extra/pools/ubuntu-26.04-amd64" {
		t.Fatalf("named pool data directory = %s", got)
	}
	if got := cfg.DefaultRoutes()["acceptance-ubuntu-amd64"]; got != pools[1].ID {
		t.Fatalf("prefixed route belongs to %q", got)
	}
}

func TestPoolConfigDoesNotSerializeLegacyVMSettings(t *testing.T) {
	cfg := Defaults()
	cfg.GitHub.ScopeURL = "https://github.com/example/repo"
	cfg.GitHub.AppID, cfg.GitHub.InstallationID = 1, 2
	cfg.Runner.MaxConcurrent = 77
	cfg.VM.MemoryMiB = 123456
	pool := cfg.AsRunnerPool()
	pool.MemoryMiB, pool.MaxConcurrent = 4096, 1
	cfg.RunnerPools = map[string]RunnerPool{"default": pool}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("123456")) || bytes.Contains(data, []byte("max_concurrent: 77")) {
		t.Fatalf("legacy fields were serialized: %s", data)
	}
	got, err := LoadReader("config", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Runner.Execute {
		t.Fatal("reopened configuration lost pool editing mode")
	}
	selected := got.ExpandPools()[0].Config
	if selected.Runner.MaxConcurrent != 1 || selected.VM.MemoryMiB != 4096 {
		t.Fatalf("pool fields did not round trip: %s", data)
	}
}
