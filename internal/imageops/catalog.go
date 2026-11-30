package imageops

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/illusions-lab/Ephemera/internal/backend"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/imageprofile"
)

type Entry struct {
	ID, Name, Backend, Tag, Arch string
	Labels                       []string
}

type Candidate struct {
	Entry
	Config config.Config
	Err    error
}

//go:embed runner_catalog.json
var runnerCatalog []byte

func Catalog() []Entry {
	var entries []Entry
	if err := json.Unmarshal(runnerCatalog, &entries); err != nil {
		panic(fmt.Sprintf("invalid bundled runner catalog: %v", err))
	}
	return entries
}

// GitHubDefault reports whether GitHub assigns a standard latest label to
// this entry or to the same Ubuntu release on x64.
func (e Entry) GitHubDefault(catalog []Entry) bool {
	for _, label := range e.Labels {
		if strings.HasSuffix(label, "-latest") || label == "macos-latest-large" {
			return true
		}
	}
	if e.Arch != "arm64" || !strings.HasPrefix(e.ID, "ubuntu-") {
		return false
	}
	profile, _, _ := strings.Cut(e.ID, "/")
	for _, entry := range catalog {
		if entry.ID == profile+"/amd64" && slices.Contains(entry.Labels, "ubuntu-latest") {
			return true
		}
	}
	return false
}

func (e Entry) Config(cfg config.Config) config.Config {
	cfg.RunnerPools = nil
	if e.Matches(cfg) {
		return cfg
	}
	cfg.VM.Backend, cfg.VM.Image, cfg.VM.Arch = e.Backend, e.Tag, e.Arch
	cfg.VM.Recipe, cfg.VM.ImageRef, cfg.VM.AppleToolchain = "", "", ""
	cfg.VM.Profile, _, _ = strings.Cut(e.ID, "/")
	return cfg
}

// PoolID is stable across selections of the same version and architecture.
func (e Entry) PoolID() string { return strings.ReplaceAll(e.ID, "/", "-") }

// NewPool creates a selection without changing the installed or saved configuration.
func (e Entry) NewPool(cfg config.Config) config.RunnerPool {
	projected := e.Config(cfg)
	pool := projected.AsRunnerPool()
	pool.ScaleSetName = cmp.Or(cfg.GitHub.RoutePrefix, "ephemera") + "-" + e.PoolID()
	pool.Labels = nil
	if e.Backend == "qemu" {
		pool.VCPUs, pool.MemoryMiB, pool.DiskGiB = 2, 4096, 12
	}
	pool.MaxConcurrent = 1
	pool.PrepareOnly = false
	return pool
}

// Matches recognizes a configured pool even when it has a custom ID or name.
func (e Entry) Matches(cfg config.Config) bool {
	if cfg.VM.Image != e.Tag || cfg.VM.Arch != e.Arch || cfg.VM.Backend != e.Backend {
		return false
	}
	profile, _, _ := strings.Cut(e.ID, "/")
	if cfg.VM.Profile != "" {
		return cfg.VM.Profile == profile
	}
	return profile == e.Tag || profile == "ubuntu-24.04" && e.Tag == "ubuntu" || profile == "macos-26" && e.Tag == "macos"
}

func Candidates(cfg config.Config, host imageprofile.Host) []Candidate {
	pools := ConfiguredPools(cfg)
	var result []Candidate
	for _, entry := range Catalog() {
		selected := entry.Config(cfg)
		for _, pool := range pools {
			if entry.Matches(pool.Config) {
				selected = pool.Config
				break
			}
		}
		_, err := backend.ResolveImage(selected, host)
		result = append(result, Candidate{Entry: entry, Config: selected, Err: err})
	}
	return result
}

func Resolve(cfg config.Config, host imageprofile.Host, id string) (config.Config, error) {
	for _, pool := range ConfiguredPools(cfg) {
		if pool.ID == id {
			_, err := backend.ResolveImage(pool.Config, host)
			return pool.Config, err
		}
	}
	for _, entry := range Candidates(cfg, host) {
		profile, _, _ := strings.Cut(entry.ID, "/")
		if entry.ID == id || entry.PoolID() == id || (profile == id || slices.Contains(entry.Labels, id)) && entry.Arch == host.GOARCH {
			return entry.Config, entry.Err
		}
	}
	return cfg, fmt.Errorf("unknown image %q; run ephe image available", id)
}

// ConfiguredPools includes both running and prepare-only image selections.
func ConfiguredPools(cfg config.Config) []config.PoolConfig {
	if cfg.RunnerPools == nil {
		return cfg.ExpandPools()
	}
	pools := make([]config.PoolConfig, 0, len(cfg.RunnerPools))
	for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
		pool := cfg.ProjectPool(cfg.RunnerPools[id])
		if pool.GitHub.ScaleSetName == "" {
			pool.GitHub.ScaleSetName = id
		}
		pools = append(pools, config.PoolConfig{ID: id, Config: pool})
	}
	return pools
}

// Stage selects a pool for the next config apply, retaining existing resources
// and Scale Set naming when only the mode changes.
func Stage(cfg config.Config, host imageprofile.Host, name string, prepareOnly bool) (config.Config, error) {
	selected, err := Resolve(cfg, host, name)
	if err != nil {
		return cfg, err
	}
	next := cfg
	next.Runner.Execute = true
	next.RunnerPools = maps.Clone(cfg.RunnerPools)
	if cfg.RunnerPools == nil {
		next.RunnerPools = make(map[string]config.RunnerPool)
		if cfg.Runner.Execute {
			next.RunnerPools["default"] = cfg.AsRunnerPool()
		}
	}
	for id, pool := range next.RunnerPools {
		if pool.Image == selected.VM.Image && pool.Arch == selected.VM.Arch {
			pool.PrepareOnly = prepareOnly
			next.RunnerPools[id] = pool
			return next, next.Validate()
		}
	}
	for _, entry := range Catalog() {
		if entry.Matches(selected) {
			pool := entry.NewPool(selected)
			pool.PrepareOnly = prepareOnly
			if _, exists := next.RunnerPools[entry.PoolID()]; exists {
				return cfg, fmt.Errorf("pool ID %q is already configured for another image", entry.PoolID())
			}
			next.RunnerPools[entry.PoolID()] = pool
			return next, next.Validate()
		}
	}
	return cfg, fmt.Errorf("image %q is not listed in the catalog", name)
}
