package image

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var legacyCacheKey = regexp.MustCompile(`^ubuntu(-26\.04)?-(amd64|arm64)-[0-9a-f]{64}$`)

// MigrateCacheOwnership repairs baseline cache entries with the service stopped.
func MigrateCacheOwnership(ctx context.Context, path string, uid, gid int) error {
	root, err := openCacheEntry(unix.AT_FDCWD, path, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := root.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		key, _, repair := strings.Cut(name, ".repair-")
		if !repair {
			key = strings.TrimSuffix(strings.TrimSuffix(name, ".lock"), ".active")
		}
		if name == "downloads" {
			if err := migrateDownloads(ctx, root, uid, gid); err != nil {
				return err
			}
			continue
		}
		if name == "channel" {
			continue
		}
		if !legacyCacheKey.MatchString(key) {
			return fmt.Errorf("unrecognized cache entry %s", filepath.Join(path, name))
		}
		if name == key+".active" {
			target, err := os.Readlink(filepath.Join(path, name))
			if err != nil || filepath.Base(target) != target || !strings.HasPrefix(target, key+".repair-") {
				return fmt.Errorf("invalid cache link %s", name)
			}
			continue
		}
		file, err := openCacheEntry(int(root.Fd()), name, name != key+".lock")
		if err != nil {
			return err
		}
		err = migrateEntry(ctx, file, path, name, uid, gid)
		file.Close()
		if err != nil {
			return err
		}
	}
	return root.Chown(uid, gid)
}

func openCacheEntry(parent int, name string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(parent, name, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("open cache entry %s: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func migrateEntry(ctx context.Context, file *os.File, root, name string, uid, gid int) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return err
	}
	if st.Uid == uint32(uid) {
		return nil
	}
	if st.Uid != 0 {
		return fmt.Errorf("unexpected owner of %s", filepath.Join(root, name))
	}
	if st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink == 1 && strings.HasSuffix(name, ".lock") {
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return err
		}
		return file.Chown(uid, gid)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("unexpected cache file type for %s", name)
	}

	// Refuse symlinks, hard links, and mount boundaries before changing ownership.
	entries, err := file.ReadDir(-1)
	if err != nil {
		return err
	}
	if len(entries) != 2 {
		return fmt.Errorf("unexpected contents in image directory %s", name)
	}
	files := make(map[string]*os.File, 2)
	for _, child := range []string{"image.qcow2", "manifest.json"} {
		f, err := openCacheEntry(int(file.Fd()), child, false)
		if err != nil {
			return err
		}
		defer f.Close()
		files[child] = f
		var info unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &info); err != nil {
			return err
		}
		if info.Dev != st.Dev || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 || (info.Uid != 0 && info.Uid != uint32(uid)) {
			return fmt.Errorf("unexpected cache file %s/%s", name, child)
		}
	}
	var record manifest
	if err := json.NewDecoder(io.LimitReader(files["manifest.json"], 4096)).Decode(&record); err != nil || !validSHA256(record.SHA256) {
		return fmt.Errorf("invalid cache manifest in %s", name)
	}
	digest, err := hashReader(ctx, files["image.qcow2"])
	if err != nil {
		return err
	}
	if digest != record.SHA256 {
		return fmt.Errorf("cached image SHA-256 mismatch in %s", name)
	}
	return file.Chown(uid, gid)
}

func migrateDownloads(ctx context.Context, root *os.File, uid, gid int) error {
	dir, err := openCacheEntry(int(root.Fd()), "downloads", true)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return err
	}
	var parent unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &parent); err != nil {
		return err
	}
	st := info.Sys().(*syscall.Stat_t)
	if uint64(st.Dev) != uint64(parent.Dev) || (st.Uid != 0 && st.Uid != uint32(uid)) {
		return errors.New("unexpected mount or owner of image downloads directory")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !validSHA256(name) {
			return fmt.Errorf("unrecognized download %s", name)
		}
		if err := migrateDownload(ctx, dir, name, uid, gid, parent.Dev); err != nil {
			return err
		}
	}
	return dir.Chown(uid, gid)
}

func migrateDownload(ctx context.Context, dir *os.File, name string, uid, gid int, device uint64) error {
	file, err := openCacheEntry(int(dir.Fd()), name, false)
	if err != nil {
		return err
	}
	defer file.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return err
	}
	if st.Dev != device || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || (st.Uid != 0 && st.Uid != uint32(uid)) {
		return fmt.Errorf("unexpected download file %s", name)
	}
	if st.Uid == uint32(uid) {
		return nil
	}
	digest, err := hashReader(ctx, file)
	if err != nil {
		return err
	}
	if digest != name {
		return fmt.Errorf("cached download SHA-256 mismatch for %s", name)
	}
	return file.Chown(uid, gid)
}
