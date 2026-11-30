package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/imageprofile"
)

func TestLegacyUbuntuRecipeKeepsBuildInputs(t *testing.T) {
	for _, tag := range []string{"ubuntu", "ubuntu-26.04"} {
		for _, arch := range []string{"amd64", "arm64"} {
			cfg := config.Defaults()
			cfg.VM.Backend, cfg.VM.Image, cfg.VM.Arch = "qemu", tag, arch
			old, err := cfg.ImageConfig()
			if err != nil {
				t.Fatal(err)
			}
			resolved, err := ResolveImage(cfg, imageprofile.Host{GOOS: "linux", GOARCH: arch})
			if err != nil {
				t.Fatal(err)
			}
			if got := ubuntuConfig(cfg, resolved); got != old {
				t.Fatalf("%s/%s build inputs changed: got %+v, want %+v", tag, arch, got, old)
			}
		}
	}
}

func TestImageCandidateRejectsUnavailableUpstream(t *testing.T) {
	cfg := config.Defaults()
	cfg.VM.Backend, cfg.VM.Image, cfg.VM.Arch, cfg.VM.Recipe = "qemu", "ubuntu", "amd64", "upstream"
	var resolution *imageprofile.Error
	if err := CheckImageCandidate(context.Background(), cfg, t.TempDir()); !errors.As(err, &resolution) || resolution.Code != imageprofile.MissingBuilder {
		t.Fatalf("expected no upstream builder, got %v", err)
	}
}
