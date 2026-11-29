package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strconv"

	"github.com/illusions-lab/Ephemera/internal/host"
	"github.com/illusions-lab/Ephemera/internal/image"
)

func migrateCache(args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("run sudo ephe image migrate-cache")
	}
	if len(args) == 0 {
		cmd := exec.Command("/opt/ephemera/recover-install", "--migrate-cache")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	if len(args) != 1 || args[0] != "--stopped-service" {
		return errors.New("unexpected image migration arguments")
	}
	state, err := exec.Command("systemctl", "show", "-p", "ActiveState", "--value", "ephemera.service").Output()
	if err != nil {
		return err
	}
	if string(state) != "inactive\n" && string(state) != "failed\n" {
		return errors.New("stop the Ephemera service before migrating its cache")
	}
	account, err := user.Lookup("ephemera")
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid <= 0 {
		return errors.New("invalid Ephemera service UID")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid <= 0 {
		return errors.New("invalid Ephemera service GID")
	}
	return image.MigrateCacheOwnership(context.Background(), host.ImageCache(), uid, gid)
}
