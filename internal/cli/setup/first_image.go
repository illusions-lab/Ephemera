package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/host"
	"github.com/illusions-lab/Ephemera/internal/imageops"
	"github.com/illusions-lab/Ephemera/internal/imageprofile"
	"github.com/illusions-lab/Ephemera/internal/service"
)

func chooseFirstRunMode(cfg *config.Config) error {
	return huh.NewSelect[bool]().Title("How will you use this server?").Options(
		huh.NewOption("Execute jobs: use this server as a GitHub Actions runner host", true),
		huh.NewOption("Observe only: verify the GitHub connection without accepting jobs", false),
	).Value(&cfg.Runner.Execute).Run()
}

func choosePools(cfg *config.Config) ([]string, error) {
	host := imageprofile.Host{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	var options, unavailableOptions []huh.Option[string]
	unavailable := make(map[string]error)
	var preferred string
	var selected []string
	pools := maps.Clone(cfg.RunnerPools)
	if pools == nil {
		pools = make(map[string]config.RunnerPool)
	}
	for id := range pools {
		selected = append(selected, id)
	}
	catalog := imageops.Catalog()
	for _, candidate := range imageops.Candidates(*cfg, host) {
		id := candidate.PoolID()
		for _, pool := range cfg.ExpandPools() {
			if _, exists := cfg.RunnerPools[pool.ID]; exists && candidate.Matches(pool.Config) {
				id = pool.ID
				break
			}
		}
		if candidate.Err != nil {
			if _, exists := pools[id]; !exists {
				unavailable[id] = candidate.Err
				reason := candidate.Err.Error()
				var diagnostic *imageprofile.Error
				if errors.As(candidate.Err, &diagnostic) {
					reason = diagnostic.Detail
				}
				unavailableOptions = append(unavailableOptions, huh.NewOption(candidate.Name+" ("+candidate.Arch+") · "+reason, id))
				continue
			}
		} else if preferred == "" && candidate.GitHubDefault(catalog) {
			preferred = id
		}
		options = append(options, huh.NewOption(candidate.Name+" ("+candidate.Arch+")", id))
		if _, exists := pools[id]; !exists {
			pools[id] = candidate.NewPool(*cfg)
		}
	}
	// Keep existing custom entries editable even if they have disappeared from the catalog.
	for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
		if !slices.ContainsFunc(options, func(option huh.Option[string]) bool { return option.Value == id }) {
			options = append(options, huh.NewOption(poolName(pools[id])+" ("+pools[id].Arch+")", id))
		}
	}
	if len(options) == 0 {
		return nil, fmt.Errorf("no supported job images for %s/%s; run ephe image available --all", host.GOOS, host.GOARCH)
	}
	if len(selected) == 0 {
		if preferred != "" {
			selected = []string{preferred}
		}
	}
	options = append(options, unavailableOptions...)
	if runtime.GOOS == "darwin" {
		id := options[0].Value
		if len(selected) > 0 {
			id = selected[0]
		}
		if err := huh.NewSelect[string]().Title("Which operating system should this host support?").
			Options(options...).Validate(func(id string) error { return unavailable[id] }).Value(&id).Run(); err != nil {
			return nil, err
		}
		selected = []string{id}
	} else if err := huh.NewMultiSelect[string]().Title("Which operating systems should this host support?").
		Description("Select one or more images. The unversioned route goes to the highest version that accepts jobs.").
		Height(min(len(options)+4, 12)).
		Options(options...).Validate(func(ids []string) error {
		if len(ids) == 0 {
			return fmt.Errorf("select at least one image")
		}
		for _, id := range ids {
			if err := unavailable[id]; err != nil {
				return fmt.Errorf("%w; deselect this image to continue", err)
			}
		}
		return nil
	}).Value(&selected).Run(); err != nil {
		return nil, err
	}

	previous := cfg.RunnerPools
	next := make(map[string]config.RunnerPool, len(selected))
	var added []string
	for _, id := range selected {
		next[id] = pools[id]
		if _, exists := previous[id]; !exists {
			added = append(added, id)
		}
	}
	cfg.RunnerPools = next
	if len(next) > 1 {
		fmt.Print(defaultRoutePreview(*cfg))
	}
	return added, nil
}

func poolName(pool config.RunnerPool) string {
	for _, entry := range imageops.Catalog() {
		if entry.Tag == pool.Image && entry.Arch == pool.Arch {
			return entry.Name
		}
	}
	return cmp.Or(pool.Profile, pool.Image)
}

func editPool(cfg *config.Config, id string) error {
	pool := cfg.RunnerPools[id]
	prefix := poolName(pool)
	if err := huh.NewSelect[bool]().Title(prefix+" · Job intake").Options(
		huh.NewOption("Run jobs", false), huh.NewOption("Prepare image only", true),
	).Value(&pool.PrepareOnly).Run(); err != nil {
		return err
	}

	cpus := strconv.Itoa(pool.VCPUs)
	memory := strconv.Itoa(pool.MemoryMiB)
	disk := strconv.Itoa(pool.DiskGiB)
	concurrency := strconv.Itoa(pool.MaxConcurrent)
	var advanced bool
	fields := []huh.Field{
		huh.NewInput().Title("CPU cores per job VM").Value(&cpus).Validate(intRange(1, math.MaxInt32)),
		huh.NewInput().Title("Memory per job VM (MiB)").Value(&memory).Validate(intRange(1, math.MaxInt32)),
		huh.NewInput().Title("Disk per job VM (GiB)").Description("Use 0 to inherit the image default.").Value(&disk).Validate(poolDisk),
	}
	if !pool.PrepareOnly {
		fields = append(fields, huh.NewInput().Title("Maximum concurrent jobs for this image").Value(&concurrency).Validate(intRange(1, math.MaxInt32)))
	}
	fields = append(fields, huh.NewConfirm().Title("Open advanced pool settings?").Negative("Use defaults").Affirmative("Open").Value(&advanced))
	if err := huh.NewForm(huh.NewGroup(fields...)).Run(); err != nil {
		return err
	}

	pool.VCPUs, _ = strconv.Atoi(strings.TrimSpace(cpus))
	pool.MemoryMiB, _ = strconv.Atoi(strings.TrimSpace(memory))
	pool.DiskGiB, _ = strconv.Atoi(strings.TrimSpace(disk))
	pool.MaxConcurrent, _ = strconv.Atoi(strings.TrimSpace(concurrency))
	if advanced {
		labels := strings.Join(pool.Labels, ", ")
		fields := []huh.Field{
			huh.NewInput().Title(prefix + " · Scale Set name").Value(&pool.ScaleSetName).Validate(requiredInput),
			huh.NewInput().Title("Additional labels").Value(&labels),
			huh.NewSelect[string]().Title("Image recipe").Options(
				huh.NewOption("Automatic", ""), huh.NewOption("Default", "default"), huh.NewOption("Official upstream", "upstream"),
			).Value(&pool.Recipe),
		}
		if pool.Image == "macos" {
			fields = append(fields,
				huh.NewInput().Title("Tart image reference").Value(&pool.ImageRef),
				huh.NewSelect[string]().Title("Apple toolchain").Options(
					huh.NewOption("Automatic", ""), huh.NewOption("macOS", "macos"), huh.NewOption("iOS", "ios"),
				).Value(&pool.AppleToolchain),
			)
		}
		if err := huh.NewForm(huh.NewGroup(fields...)).Run(); err != nil {
			return err
		}
		pool.ScaleSetName = strings.TrimSpace(pool.ScaleSetName)
		pool.ImageRef = strings.TrimSpace(pool.ImageRef)
		pool.Labels = parseExtraLabels(labels)
	}
	cfg.RunnerPools[id] = pool
	return nil
}

func poolDisk(value string) error {
	if strings.TrimSpace(value) == "0" {
		return nil
	}
	return intRange(12, 1024)(value)
}

func defaultRoutePreview(cfg config.Config) string {
	var summary strings.Builder
	routes := cfg.DefaultRoutes()
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		id := routes[route]
		fmt.Fprintf(&summary, "Default runs-on: %s → %s\n", route, poolName(cfg.RunnerPools[id]))
	}
	return summary.String()
}

func poolPreview(cfg config.Config) string {
	if !cfg.Runner.Execute {
		return "Check GitHub access without accepting jobs."
	}
	var summary strings.Builder
	if cfg.GitHub.ScopeURL != "" {
		fmt.Fprintf(&summary, "GitHub: %s · runner group %s\n", cfg.GitHub.ScopeURL, cfg.RunnerGroup())
	}
	pools := cfg.RunnerPools
	if pools == nil {
		pools = map[string]config.RunnerPool{"default": cfg.AsRunnerPool()}
	}
	var slots, cpu, memory, disk uint64
	for _, id := range slices.Sorted(maps.Keys(pools)) {
		pool := pools[id]
		name := poolName(pool)
		if pool.PrepareOnly {
			fmt.Fprintf(&summary, "%s (%s): prepare only\n", name, pool.Arch)
			continue
		}
		count := uint64(max(0, pool.MaxConcurrent))
		slots += count
		cpu += count * uint64(max(0, pool.VCPUs))
		memory += count * uint64(max(0, pool.MemoryMiB))
		disk += count * uint64(max(12, pool.DiskGiB))
		fmt.Fprintf(&summary, "%s (%s): up to %d jobs · runs-on: %s\n", name, pool.Arch, count, pool.ScaleSetName)
	}
	fmt.Fprint(&summary, defaultRoutePreview(cfg))
	fmt.Fprintf(&summary, "Host totals: %d jobs · %d vCPU · %d MiB RAM · %d GiB VM disk\n", slots, cpu, memory, disk)
	if cpu > uint64(runtime.NumCPU()) {
		fmt.Fprintf(&summary, "Warning: VM CPU demand exceeds the host's %d CPUs.\n", runtime.NumCPU())
	}
	if total, err := service.HostMemoryMiB(context.Background()); err == nil {
		memoryReserve := uint64(max(0, cfg.VM.HostReserveMiB))
		if memory > max(total, memoryReserve)-memoryReserve {
			fmt.Fprintf(&summary, "Warning: VM memory demand exceeds the host's %d MiB after a %d MiB reserve.\n", total, memoryReserve)
		}
	}
	reserve := uint64(cfg.VM.HostDiskReserveGiB)
	if reserve == 0 {
		reserve = 5
	}
	if free, err := service.AvailableDiskGiB(cfg.VMDataPath(host.StateDir())); err == nil {
		fmt.Fprintf(&summary, "VM storage: %d GiB available · %d GiB reserve\n", free, reserve)
		if disk > max(free, reserve)-reserve {
			fmt.Fprintln(&summary, "Warning: VM disk demand exceeds available storage after the reserve.")
		}
	}
	return summary.String()
}

func configurationForSave(cfg config.Config) config.Config {
	if !cfg.Runner.Execute {
		cfg.RunnerPools = nil
	} else if cfg.VM.Backend == "tart" && len(cfg.RunnerPools) == 1 {
		for _, pool := range cfg.RunnerPools {
			return cfg.ProjectPool(pool)
		}
	}
	return cfg
}

func configureNewPools(cfg *config.Config) error {
	next := *cfg
	added, err := choosePools(&next)
	if err != nil {
		return err
	}
	for _, id := range added {
		if err := editPool(&next, id); err != nil {
			return err
		}
	}
	*cfg = next
	return nil
}

// reviewPools permits edits in one place before either connecting or saving.
func reviewPools(cfg *config.Config, title, next string) error {
	var notice string
	for {
		options := []huh.Option[string]{huh.NewOption(next, "next"), huh.NewOption("Edit job intake", "runner")}
		if cfg.Runner.Execute {
			options = append(options, huh.NewOption("Change selected images", "images"))
			for _, id := range slices.Sorted(maps.Keys(cfg.RunnerPools)) {
				options = append(options, huh.NewOption("Edit "+poolName(cfg.RunnerPools[id]), "pool:"+id))
			}
			options = append(options, huh.NewOption("Advanced host settings", "host"))
		}
		var action string
		if err := huh.NewSelect[string]().Title(title).Description(poolPreview(*cfg) + notice).Options(options...).Value(&action).Run(); err != nil {
			return err
		}
		notice = ""
		var err error
		switch {
		case action == "next":
			if cfg.GitHub.AppID != 0 && cfg.GitHub.InstallationID != 0 {
				if err := configurationForSave(*cfg).Validate(); err != nil {
					notice = "\n" + err.Error()
					continue
				}
			}
			return nil
		case action == "runner":
			next := *cfg
			err = chooseFirstRunMode(&next)
			if err == nil && next.Runner.Execute && len(next.RunnerPools) == 0 {
				err = configureNewPools(&next)
			}
			if err == nil {
				*cfg = next
			}
		case action == "images":
			err = configureNewPools(cfg)
		case action == "host":
			err = editHostSettings(cfg)
		case strings.HasPrefix(action, "pool:"):
			err = editPool(cfg, strings.TrimPrefix(action, "pool:"))
		}
		if err != nil && !errors.Is(err, huh.ErrUserAborted) {
			notice = "\n" + err.Error()
		}
	}
}
