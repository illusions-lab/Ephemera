package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func runAsServiceUser(ctx context.Context, input string, args ...string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "/usr/sbin/runuser", append([]string{"-u", "ephemera", "--", binary}, args...)...)
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(input)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run as ephemera: %w", err)
	}
	return nil
}
