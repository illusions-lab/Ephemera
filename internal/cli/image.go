package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"charm.land/huh/v2"
	"github.com/charmbracelet/x/term"
	"github.com/illusions-lab/Ephemera/internal/backend"
	"github.com/illusions-lab/Ephemera/internal/cli/setup"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/host"
	"github.com/illusions-lab/Ephemera/internal/imageops"
	"github.com/illusions-lab/Ephemera/internal/imageprofile"
	"github.com/illusions-lab/Ephemera/internal/status"
	"go.yaml.in/yaml/v3"
)

func prepareImage(args []string) error {
	flags := flag.NewFlagSet("image prepare", flag.ContinueOnError)
	path := flags.String("config", host.ConfigPath(), "configuration file")
	cacheDir := flags.String("image-cache", host.ImageCache(), "image cache directory")
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if id == "" && flags.NArg() == 1 {
		id = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return errors.New("unexpected arguments to image prepare")
	}
	var cfg config.Config
	var err error
	if *path == "-" {
		cfg, err = config.LoadReader("stdin", os.Stdin)
	} else {
		cfg, err = config.Load(*path)
	}
	missingConfig := id != "" && *path == host.ConfigPath() && errors.Is(err, os.ErrNotExist)
	if missingConfig {
		cfg = defaultImageConfig()
	} else if err != nil {
		return err
	}
	if id != "" {
		cfg, err = imageops.Resolve(cfg, imageHost(), id)
		if err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return prepareConfiguredImages(ctx, cfg, *cacheDir, missingConfig, id)
}

func prepareConfiguredImages(ctx context.Context, cfg config.Config, cacheDir string, missingConfig bool, id string) error {
	for _, pool := range imageops.ConfiguredPools(cfg) {
		if err := prepareOneImage(ctx, pool.Config, cacheDir, missingConfig, id); err != nil {
			if cfg.RunnerPools != nil {
				return fmt.Errorf("prepare image for pool %s: %w", pool.ID, err)
			}
			return err
		}
	}
	return nil
}

func prepareOneImage(ctx context.Context, cfg config.Config, cacheDir string, missingConfig bool, id string) error {
	if runtime.GOOS == "linux" && os.Geteuid() == 0 && (cfg.VMImageCachePath(cacheDir) == host.ImageCache() || cfg.VM.ImageCacheDir != "") {
		if _, err := user.Lookup("ephemera"); err != nil {
			return fmt.Errorf("install the ephemera service account first or use an independent --image-cache: %w", err)
		}
		root, err := filepath.Abs(cacheDir)
		if err != nil {
			return err
		}
		if missingConfig {
			return runAsServiceUser(ctx, "", "image", "prepare", id, "--image-cache", root)
		}
		data, err := yaml.Marshal(cfg)
		if err != nil {
			return err
		}
		return runAsServiceUser(ctx, string(data), "image", "prepare", "--config", "-", "--image-cache", root)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	prepared, err := backend.PrepareImage(ctx, cfg, host.StateDir(), cacheDir, logger, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Println(prepared)
	return nil
}

func imageHost() imageprofile.Host {
	return imageprofile.Host{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

func defaultImageConfig() config.Config {
	if runtime.GOOS == "darwin" {
		return config.MacDefaults()
	}
	return config.Defaults()
}

func availableImages(args []string) error {
	flags := flag.NewFlagSet("image available", flag.ContinueOnError)
	all := flags.Bool("all", false, "show unavailable images and their requirements")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: ephe image available [--all]")
	}
	cfg, err := config.Load(host.ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		cfg = defaultImageConfig()
	} else if err != nil {
		return err
	}
	found := false
	for _, entry := range imageops.Candidates(cfg, imageHost()) {
		if entry.Err != nil {
			if *all {
				fmt.Printf("%s  %s  Unavailable: %v\n", entry.ID, entry.Name, entry.Err)
			}
			continue
		}
		recipe, _ := backend.ResolveImage(entry.Config, imageHost())
		found = true
		fmt.Printf("%s  %s  %s\n", entry.ID, entry.Name, recipe.Kind)
	}
	if !found && !*all {
		fmt.Println("No images available. Run ephe image available --all for requirements.")
	}
	return nil
}

// listImages checks named catalog entries using the same cache keys as prepare.
func listImages(args []string) error {
	flags := flag.NewFlagSet("image list", flag.ContinueOnError)
	path := flags.String("config", host.ConfigPath(), "configuration file")
	cacheDir := flags.String("image-cache", host.ImageCache(), "image cache directory")
	socket := flags.String("socket", host.StatusSocket(), "daemon status socket")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments to image list")
	}
	cfg, err := config.Load(*path)
	hasConfig := err == nil
	if *path == host.ConfigPath() && errors.Is(err, os.ErrNotExist) {
		cfg = defaultImageConfig()
	} else if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	current, currentErr := status.Read(ctx, *socket)
	active := make(map[string][]string)
	if currentErr != nil {
		fmt.Println("Running image status is unavailable.")
	} else if len(current.Pools) == 0 {
		if current.ImageUpdate != nil {
			fmt.Printf("Running Scale Set %q: %s\n", current.ScaleSet, current.ImageUpdate.Current)
		}
	} else {
		for _, pool := range current.Pools {
			if pool.ImageID != "" {
				active[pool.ImageID] = append(active[pool.ImageID], pool.ID)
			}
			version := pool.ImageID
			if pool.ImageUpdate != nil {
				version = pool.ImageUpdate.Current
			}
			if version != "" {
				fmt.Printf("Pool %s: %s/%s · %s\n", pool.ID, pool.Image, pool.Arch, version)
			}
		}
	}
	if hasConfig {
		digest, err := config.Digest(cfg)
		if err != nil {
			return err
		}
		if currentErr != nil || current.ConfigDigest != digest {
			for _, pool := range imageops.ConfiguredPools(cfg) {
				fmt.Printf("Saved pool %s: %s/%s\n", pool.ID, pool.Config.VM.Image, pool.Config.VM.Arch)
			}
		}
	}
	if cfg.VM.Backend == "tart" {
		image, err := backend.CheckImage(ctx, cfg, host.StateDir(), *cacheDir)
		if err != nil {
			return err
		}
		fmt.Printf("Prepared Tart image: %s\n", image)
		return nil
	}
	records, err := imageops.Inventory(cfg, host.StateDir(), *cacheDir)
	if err != nil {
		return fmt.Errorf("read image inventory: %w", err)
	}
	if len(records) == 0 {
		fmt.Println("No cached images found.")
	}
	for _, record := range records {
		used := ""
		if ids := active[filepath.Base(filepath.Dir(record.Path))]; len(ids) != 0 {
			used = " · active pool: " + strings.Join(ids, ", ")
		}
		fmt.Printf("%s  %.1f MiB  %s%s\n", record.Image, float64(record.AllocatedBytes)/(1<<20), record.Path, used)
	}
	return ctx.Err()
}

func selectImage(args []string) error {
	flags := flag.NewFlagSet("image select", flag.ContinueOnError)
	path := flags.String("config", host.ConfigPath(), "saved configuration to update")
	prepareOnly := flags.Bool("prepare-only", false, "prepare this image without accepting jobs")
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if name == "" && flags.NArg() == 1 {
		name = flags.Arg(0)
	} else if name == "" || flags.NArg() != 0 {
		return errors.New("usage: ephe image select <image> [--prepare-only] [--config PATH]")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	before, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	next, err := imageops.Stage(cfg, imageHost(), name, *prepareOnly)
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" && len(next.RunnerPools) == 1 {
		for _, pool := range next.RunnerPools {
			next = next.ProjectPool(pool)
		}
	}
	data, err := yaml.Marshal(next)
	if err != nil {
		return err
	}
	if err := setup.SaveEditedConfig(*path, before, data); err != nil {
		return err
	}
	fmt.Printf("Saved %s. Run ephe config apply to activate the selection.\n", *path)
	routes := next.DefaultRoutes()
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		fmt.Printf("Default runs-on: %s → %s\n", route, routes[route])
	}
	return nil
}

func rollbackImage(args []string) error {
	flags := flag.NewFlagSet("image rollback", flag.ContinueOnError)
	pool := flags.String("pool", "", "runner pool ID")
	yes := flags.Bool("yes", false, "confirm the previewed rollback without a prompt")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*pool) == "" {
		return errors.New("usage: ephe image rollback --pool <id> [--yes]")
	}
	if !*yes && (!term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd())) {
		return errors.New("image rollback requires a terminal or --yes")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	preview, err := control.ImageRollback(ctx, host.StateDir(), *pool, "")
	if err != nil {
		return err
	}
	fmt.Printf("Pool %s: %s → %s\n", preview.Pool, preview.Current, preview.Previous)
	if confirmed, err := confirmImageOperation("Roll back the image for future jobs?", *yes); err != nil || !confirmed {
		return err
	}
	if _, err := control.ImageRollback(ctx, host.StateDir(), *pool, preview.Token); err != nil {
		return err
	}
	fmt.Printf("Future jobs in pool %s will use %s.\n", preview.Pool, preview.Previous)
	return nil
}

func pruneImages(args []string) error {
	flags := flag.NewFlagSet("image prune", flag.ContinueOnError)
	dryRun := flags.Bool("dry-run", false, "list eligible images without deleting them")
	yes := flags.Bool("yes", false, "confirm the previewed cleanup without a prompt")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: ephe image prune [--dry-run | --yes]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	preview, err := control.ImagePrune(ctx, host.StateDir(), "")
	if err != nil {
		return err
	}
	fmt.Println("Cleanup considers retired images in private QEMU update caches.")
	if len(preview.Candidates) == 0 {
		fmt.Println("No images eligible for cleanup.")
		return nil
	}
	for _, candidate := range preview.Candidates {
		fmt.Printf("Pool %s: %s · %.1f MiB\n", candidate.Pool, candidate.Image, float64(candidate.AllocatedBytes)/(1<<20))
	}
	fmt.Printf("Estimated space to free: %.1f MiB\n", float64(preview.AllocatedBytes)/(1<<20))
	if *dryRun {
		return nil
	}
	if confirmed, err := confirmImageOperation("Remove the images in this preview?", *yes); err != nil || !confirmed {
		return err
	}
	removed, err := control.ImagePrune(ctx, host.StateDir(), preview.Token)
	if err != nil {
		return err
	}
	fmt.Printf("Removed %d cached images.\n", len(removed.Candidates))
	return nil
}

func confirmImageOperation(question string, yes bool) (bool, error) {
	if yes {
		return true, nil
	}
	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
		return false, errors.New("confirmation requires a terminal or --yes")
	}
	var confirmed bool
	err := huh.NewConfirm().Title(question).Value(&confirmed).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return false, nil
	}
	return confirmed, err
}
