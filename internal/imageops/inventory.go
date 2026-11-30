package imageops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"github.com/illusions-lab/Ephemera/internal/config"
)

type CacheRecord struct {
	Image          string
	Path           string
	AllocatedBytes uint64
}

var ubuntuCacheEntry = regexp.MustCompile(`^(ubuntu(?:-26\.04)?)-(amd64|arm64)-[0-9a-f]{64}(?:\.repair-[0-9A-Za-z]+)?$`)

// Inventory reads complete-looking QEMU cache entries without following
// directory or disk symlinks. Cache integrity remains a separate check.
func Inventory(cfg config.Config, stateDir, cacheDir string) ([]CacheRecord, error) {
	cacheDir = cfg.VMImageCachePath(cacheDir)
	dirs := []string{cacheDir}
	if cfg.VM.ImageCacheDir != "" {
		dirs = append(dirs, filepath.Join(cacheDir, "channel"))
	} else {
		dirs = append(dirs, filepath.Join(stateDir, "image-channel", "cache"))
		pools, err := os.ReadDir(filepath.Join(stateDir, "pools"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, pool := range pools {
			if pool.IsDir() {
				dirs = append(dirs, filepath.Join(stateDir, "pools", pool.Name(), "image-channel", "cache"))
			}
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	var records []CacheRecord
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			match := ubuntuCacheEntry.FindStringSubmatch(entry.Name())
			if !entry.IsDir() || match == nil {
				continue
			}
			recordPath := filepath.Join(dir, entry.Name())
			hasManifest, err := regularFile(filepath.Join(recordPath, "manifest.json"))
			if err != nil {
				return nil, err
			}
			if !hasManifest {
				continue
			}
			disk := filepath.Join(recordPath, "image.qcow2")
			hasDisk, err := regularFile(disk)
			if err != nil {
				return nil, err
			}
			if !hasDisk {
				continue
			}
			profile := match[1]
			if profile == "ubuntu" {
				profile = "ubuntu-24.04"
			}
			size, err := AllocatedBytes(recordPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			records = append(records, CacheRecord{profile + "/" + match[2], disk, size})
		}
	}
	return records, nil
}

func regularFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() > 0, nil
}

// AllocatedBytes measures actual filesystem blocks, including sparse images.
func AllocatedBytes(path string) (uint64, error) {
	var size uint64
	seen := make(map[[2]uint64]bool)
	err := filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Blocks < 0 {
			return fmt.Errorf("could not measure allocation for %s", path)
		}
		id := [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
		if !seen[id] {
			size += uint64(stat.Blocks) * 512
			seen[id] = true
		}
		return nil
	})
	return size, err
}
