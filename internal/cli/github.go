package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/illusions-lab/Ephemera/internal/cli/setup"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/host"
)

func runGitHubCheck(args []string) error {
	flags := flag.NewFlagSet("github check", flag.ContinueOnError)
	path := flags.String("config", host.ConfigPath(), "configuration file")
	keyPath := flags.String("github-app-key", host.KeyPath(), "GitHub App PEM file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: ephe github check [--config PATH] [--github-app-key PATH]")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	key, err := config.ReadKey(*keyPath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	missing, err := setup.CheckGitHubAccess(ctx, cfg, key)
	if err != nil {
		return err
	}
	for _, name := range missing {
		fmt.Printf("Scale Set %q has not been created yet.\n", name)
	}
	fmt.Printf("GitHub access verified for %s\n", cfg.GitHub.ScopeURL)
	return nil
}
