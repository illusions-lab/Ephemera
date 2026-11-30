package config

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type RunnerPool struct {
	Image          string   `yaml:"image"`
	Arch           string   `yaml:"arch"`
	Profile        string   `yaml:"profile,omitempty"`
	Recipe         string   `yaml:"recipe,omitempty"`
	ImageRef       string   `yaml:"image_ref,omitempty"`
	AppleToolchain string   `yaml:"apple_toolchain,omitempty"`
	ScaleSetName   string   `yaml:"scale_set_name,omitempty"`
	Labels         []string `yaml:"labels,omitempty"`
	VCPUs          int      `yaml:"vcpus"`
	MemoryMiB      int      `yaml:"memory_mib"`
	DiskGiB        int      `yaml:"disk_gib,omitempty"`
	MaxConcurrent  int      `yaml:"max_concurrent"`
	PrepareOnly    bool     `yaml:"prepare_only,omitempty"`
}

type PoolConfig struct {
	ID     string
	Config Config
}

var poolID = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

func (cfg Config) AsRunnerPool() RunnerPool {
	vm := cfg.VM
	p := RunnerPool{Image: vm.Image, Arch: vm.Arch, Profile: vm.Profile, Recipe: vm.Recipe,
		ImageRef: vm.ImageRef, AppleToolchain: vm.AppleToolchain, ScaleSetName: cfg.GitHub.ScaleSetName,
		VCPUs: vm.VCPUs, MemoryMiB: vm.MemoryMiB, DiskGiB: vm.DiskGiB, MaxConcurrent: cfg.Runner.MaxConcurrent}
	if cfg.GitHub.Labels != nil {
		p.Labels = slices.Clone(*cfg.GitHub.Labels)
	}
	return p
}

func (cfg Config) ProjectPool(p RunnerPool) Config {
	cfg.RunnerPools = nil
	cfg.VM.Image, cfg.VM.Arch, cfg.VM.Profile, cfg.VM.Recipe = p.Image, p.Arch, p.Profile, p.Recipe
	cfg.VM.ImageRef, cfg.VM.AppleToolchain = p.ImageRef, p.AppleToolchain
	cfg.VM.VCPUs, cfg.VM.MemoryMiB, cfg.VM.DiskGiB = p.VCPUs, p.MemoryMiB, p.DiskGiB
	cfg.Runner.MaxConcurrent = p.MaxConcurrent
	cfg.Runner.Execute = !p.PrepareOnly
	cfg.GitHub.ScaleSetName = p.ScaleSetName
	cfg.GitHub.Labels = nil
	if p.Labels != nil {
		labels := slices.Clone(p.Labels)
		cfg.GitHub.Labels = &labels
	}
	return cfg
}

func (cfg Config) ExpandPools() []PoolConfig {
	if cfg.RunnerPools == nil {
		return []PoolConfig{{ID: "default", Config: cfg}}
	}
	var pools []PoolConfig
	routes := cfg.DefaultRoutes()
	for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
		p := cfg.RunnerPools[id]
		if p.PrepareOnly {
			continue
		}
		pool := cfg.ProjectPool(p)
		if id != "default" && pool.VM.Backend == "qemu" && pool.VM.DataDir != "" {
			pool.VM.DataDir = filepath.Join(pool.VM.DataDir, "pools", id)
		}
		for label, owner := range routes {
			if owner == id && !strings.EqualFold(label, p.ScaleSetName) {
				labels := append(slices.Clone(p.Labels), label)
				pool.GitHub.Labels = &labels
			}
		}
		pools = append(pools, PoolConfig{ID: id, Config: pool})
	}
	return pools
}

func (p RunnerPool) ubuntuVersion() int {
	name := p.Image
	if name == "ubuntu" {
		return 2404
	}
	major, minor, ok := strings.Cut(strings.TrimPrefix(name, "ubuntu-"), ".")
	if !ok || !strings.HasPrefix(name, "ubuntu-") {
		return 0
	}
	x, ex := strconv.Atoi(major)
	y, ey := strconv.Atoi(minor)
	if ex != nil || ey != nil {
		return 0
	}
	return x*100 + y
}

func (cfg Config) DefaultRoutes() map[string]string {
	routes := make(map[string]string)
	for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
		p := cfg.RunnerPools[id]
		if p.PrepareOnly || p.ubuntuVersion() == 0 {
			continue
		}
		prefix := cfg.GitHub.RoutePrefix
		if prefix == "" {
			prefix = "ephemera"
		}
		label := prefix + "-ubuntu-" + p.Arch
		if p.ubuntuVersion() > cfg.RunnerPools[routes[label]].ubuntuVersion() {
			routes[label] = id
		}
	}
	return routes
}

func (cfg Config) validatePools() error {
	if cfg.GitHub.RoutePrefix != "" && !poolID.MatchString(cfg.GitHub.RoutePrefix) {
		return fmt.Errorf("invalid github.route_prefix %q", cfg.GitHub.RoutePrefix)
	}
	if len(cfg.RunnerPools) == 0 {
		return fmt.Errorf("runner_pools must contain at least one pool")
	}
	routes := cfg.DefaultRoutes()
	names := make(map[string]string)
	for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
		p := cfg.RunnerPools[id]
		if !poolID.MatchString(id) {
			return fmt.Errorf("invalid runner pool ID %q", id)
		}
		candidate := cfg.ProjectPool(p)
		if p.PrepareOnly && candidate.GitHub.ScaleSetName == "" {
			candidate.GitHub.ScaleSetName = id
		}
		if err := candidate.Validate(); err != nil {
			return fmt.Errorf("pool %s: %w", id, err)
		}
		if p.PrepareOnly {
			continue
		}
		if cfg.VM.Backend == "tart" && len(cfg.ExpandPools()) > 1 {
			return fmt.Errorf("Tart supports one running pool")
		}
		for _, name := range append([]string{p.ScaleSetName}, p.Labels...) {
			name = strings.ToLower(name)
			if owner := routes[name]; owner != "" && owner != id {
				return fmt.Errorf("routing name %q belongs to pool %s but is configured on pool %s", name, owner, id)
			}
			if owner := names[name]; owner != "" && owner != id {
				return fmt.Errorf("routing name %q is shared by pools %s and %s", name, owner, id)
			}
			names[name] = id
		}
	}
	return nil
}

// MarshalYAML writes per-pool image and capacity fields only in runner_pools.
func (cfg Config) MarshalYAML() (any, error) {
	type wireConfig Config
	if cfg.RunnerPools == nil {
		return wireConfig(cfg), nil
	}
	var node yaml.Node
	if err := node.Encode(wireConfig(cfg)); err != nil {
		return nil, err
	}
	exclude := map[string][]string{
		"vm":     {"image", "arch", "profile", "recipe", "image_ref", "apple_toolchain", "vcpus", "memory_mib", "disk_gib"},
		"runner": {"execute", "max_concurrent"},
	}
	for i := 0; i < len(node.Content); i += 2 {
		keys := exclude[node.Content[i].Value]
		if len(keys) == 0 {
			continue
		}
		mapping := node.Content[i+1]
		for j := 0; j < len(mapping.Content); {
			if slices.Contains(keys, mapping.Content[j].Value) {
				mapping.Content = slices.Delete(mapping.Content, j, j+2)
			} else {
				j += 2
			}
		}
	}
	return &node, nil
}
