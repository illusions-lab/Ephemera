package image

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestMigrateLegacyCache(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("ownership migration requires root")
	}
	ctx := context.Background()
	root := t.TempDir()
	key := "ubuntu-arm64-" + strings.Repeat("a", 64)
	dir := filepath.Join(root, key)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	disk := []byte("test image")
	downloads := filepath.Join(root, "downloads")
	if err := os.Mkdir(downloads, 0700); err != nil {
		t.Fatal(err)
	}
	download := filepath.Join(downloads, fmt.Sprintf("%x", sha256.Sum256(disk)))
	if err := os.WriteFile(download, disk, 0600); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		filepath.Join(dir, "image.qcow2"):   disk,
		filepath.Join(dir, "manifest.json"): fmt.Appendf(nil, `{"sha256":"%x"}`, sha256.Sum256(disk)),
		filepath.Join(root, key+".lock"):    nil,
	} {
		mode := os.FileMode(0444)
		if strings.HasSuffix(name, ".lock") {
			mode = 0600
		}
		if err := os.WriteFile(name, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := MigrateCacheOwnership(ctx, root, 65534, 65534); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := verifiedImage(ctx, dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, dir, downloads, download, filepath.Join(root, key+".lock")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if owner := info.Sys().(*syscall.Stat_t).Uid; owner != 65534 {
			t.Fatalf("%s owner = %d", path, owner)
		}
	}
}
