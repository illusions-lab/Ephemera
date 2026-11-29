//go:build !linux

package cli

import "errors"

func migrateCache(_ []string) error {
	return errors.New("image cache ownership migration is available on Linux")
}
