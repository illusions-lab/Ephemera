package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/illusions-lab/Ephemera/internal/backend"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/host"
	"go.yaml.in/yaml/v3"
)

func prepareImage(args []string) error {
	flags := flag.NewFlagSet("image prepare", flag.ContinueOnError)
	path := flags.String("config", host.ConfigPath(), "configuration file")
	cacheDir := flags.String("image-cache", host.ImageCache(), "image cache directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments to image prepare")
	}
	var cfg config.Config
	var err error
	if *path == "-" {
		cfg, err = config.LoadReader("stdin", os.Stdin)
	} else {
		cfg, err = config.Load(*path)
	}
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if runtime.GOOS == "linux" && os.Geteuid() == 0 && (cfg.VMImageCachePath(*cacheDir) == host.ImageCache() || cfg.VM.ImageCacheDir != "") {
		if _, err := user.Lookup("ephemera"); err != nil {
			return fmt.Errorf("install the ephemera service account first or use an independent --image-cache: %w", err)
		}
		root, err := filepath.Abs(*cacheDir)
		if err != nil {
			return err
		}
		data, err := yaml.Marshal(cfg)
		if err != nil {
			return err
		}
		return runAsServiceUser(ctx, string(data), "image", "prepare", "--config", "-", "--image-cache", root)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	prepared, err := backend.PrepareImage(ctx, cfg, host.StateDir(), *cacheDir, logger, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Println(prepared)
	return nil
}
