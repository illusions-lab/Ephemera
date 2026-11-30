package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/illusions-lab/Ephemera/internal/control"
	"github.com/illusions-lab/Ephemera/internal/image"
	"golang.org/x/sys/unix"
)

func (r *reconciler) manualPrune(ctx context.Context, request control.PruneRequest) control.Snapshot {
	u := r.images
	empty := control.PrunePreview{}
	if u == nil || u.privatePruneRoot == "" {
		return control.Snapshot{Prune: &empty}
	}
	if r.draining || r.intakePaused != nil && r.intakePaused() {
		return control.Snapshot{Error: "pool is paused or draining"}
	}
	if u.pruneGuard != nil {
		if err := u.pruneGuard(); err != nil {
			return control.Snapshot{Error: err.Error()}
		}
	}
	if !u.preparing.TryLock() {
		return control.Snapshot{Error: "an image is being prepared; retry the cleanup later"}
	}
	defer u.preparing.Unlock()

	var paths []string
	var candidates []control.PruneCandidate
	var evidence strings.Builder
	locks := make(map[string]*os.File)
	defer func() {
		for _, file := range locks {
			_ = file.Close()
		}
	}()
	retired := slices.Clone(u.state.Retired)
	slices.Sort(retired)
	for _, disk := range slices.Compact(retired) {
		if err := ctx.Err(); err != nil {
			return control.Snapshot{Error: err.Error()}
		}
		if disk == u.baseline.id || disk == u.previous.id || r.imageInUse(disk) || u.managed == nil || !u.managed(disk) {
			continue
		}
		dir := filepath.Dir(disk)
		if filepath.Dir(dir) != u.privatePruneRoot {
			continue
		}
		key, _, _ := strings.Cut(filepath.Base(dir), ".repair-")
		if locks[key] == nil {
			file := tryPruneLock(filepath.Join(u.privatePruneRoot, key+".lock"))
			if file == nil {
				continue
			}
			locks[key] = file
		}
		size, manifest, ok := verifyPruneCandidate(ctx, u.privatePruneRoot, disk)
		if ok {
			paths = append(paths, disk)
			candidates = append(candidates, control.PruneCandidate{Pool: request.Pool, Image: filepath.Base(filepath.Dir(disk)), AllocatedBytes: size})
			evidence.WriteString(manifest)
			evidence.WriteByte('\n')
		}
	}
	if err := ctx.Err(); err != nil {
		return control.Snapshot{Error: err.Error()}
	}
	preview := control.NewPrunePreview(candidates, evidence.String())
	if request.Token == "" {
		return control.Snapshot{Prune: &preview}
	}
	if request.Token != preview.Token {
		return control.Snapshot{Error: "pool image list changed; preview the cleanup again"}
	}

	var failures []error
	var removed []string
	for _, disk := range paths {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			break
		}
		if err := os.RemoveAll(filepath.Dir(disk)); err != nil {
			failures = append(failures, fmt.Errorf("remove retired image %s: %w", filepath.Base(filepath.Dir(disk)), err))
			continue
		}
		removed = append(removed, disk)
	}
	if len(removed) != 0 {
		next := u.state
		next.Retired = slices.DeleteFunc(slices.Clone(next.Retired), func(id string) bool { return slices.Contains(removed, id) })
		failures = append(failures, u.save(next))
	}
	if err := errors.Join(failures...); err != nil {
		return control.Snapshot{Error: err.Error()}
	}
	return control.Snapshot{Prune: &preview}
}

// Only private, retired QEMU channel caches are eligible. Keep artifacts
// reached by a repair index or whose ownership or digest cannot be verified.
func verifyPruneCandidate(ctx context.Context, root, disk string) (uint64, string, bool) {
	dir := filepath.Dir(disk)
	if !filepath.IsAbs(root) || filepath.Dir(dir) != root || filepath.Base(disk) != "image.qcow2" {
		return 0, "", false
	}
	rootStat, ok := ownedCacheEntry(root, true)
	if !ok {
		return 0, "", false
	}
	dirStat, ok := ownedCacheEntry(dir, true)
	if !ok || dirStat.Dev != rootStat.Dev {
		return 0, "", false
	}
	key, _, _ := strings.Cut(filepath.Base(dir), ".repair-")
	target, err := os.Readlink(filepath.Join(root, key+".active"))
	if err == nil {
		if filepath.Base(target) != target || !strings.HasPrefix(target, key+".repair-") || target == filepath.Base(dir) {
			return 0, "", false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, "", false
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		return 0, "", false
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	for _, path := range []string{manifestPath, disk} {
		stat, ok := ownedCacheEntry(path, false)
		if !ok || stat.Dev != dirStat.Dev || stat.Nlink != 1 {
			return 0, "", false
		}
	}
	if err := image.VerifyCacheDirectory(ctx, dir); err != nil {
		return 0, "", false
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return 0, "", false
	}
	size, err := allocatedImageBytes(dir)
	return size, string(manifest), err == nil
}

func ownedCacheEntry(path string, directory bool) (*syscall.Stat_t, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm()&0022 != 0 {
		return nil, false
	}
	if directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		return nil, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return stat, ok && stat.Uid == uint32(os.Geteuid())
}

func tryPruneLock(path string) *os.File {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		_ = file.Close()
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 ||
		unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		_ = file.Close()
		return nil
	}
	return file
}
