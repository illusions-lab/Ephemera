package imageprofile

import (
	"errors"
	"testing"

	"github.com/illusions-lab/Ephemera/internal/image"
	"github.com/illusions-lab/Ephemera/internal/macos"
)

const hostXcodeRef = "local:apple-macos-01234567-89ab-cdef-0123-456789abcdef"
const upstreamTartRef = "local:github-macos26-01234567-89ab-cdef-0123-456789abcdef"

func TestResolveUbuntu(t *testing.T) {
	for _, tc := range []struct {
		tag, arch, profile, state, channel string
	}{
		{"ubuntu", "amd64", "ubuntu-24.04", "state.json", "linux/amd64"},
		{"ubuntu", "arm64", "ubuntu-24.04", "state.json", "linux/arm64"},
		{"ubuntu-26.04", "arm64", "ubuntu-26.04", "ubuntu-26.04-arm64-state.json", "linux/ubuntu-26.04/arm64"},
	} {
		t.Run(tc.tag+"/"+tc.arch, func(t *testing.T) {
			request := Request{Backend: "qemu", Image: tc.tag, Arch: tc.arch}
			host := Host{"linux", tc.arch}
			selected, err := Resolve(request, host)
			if err != nil || selected.Profile != tc.profile || selected.Kind != Ubuntu ||
				selected.StateFile != tc.state || selected.ChannelPlatform != tc.channel {
				t.Fatalf("unexpected selection %+v, error %v", selected, err)
			}
			want, err := image.DefaultSource(image.Platform{Tag: tc.tag, Arch: tc.arch})
			if err != nil || selected.Source == nil || *selected.Source != want {
				t.Fatalf("unexpected stock source %+v, want %+v (%v)", selected.Source, want, err)
			}
			request.Source = &want
			first, err := Resolve(request, host)
			if err != nil || first.ChannelPlatform != "" || first.StateFile == selected.StateFile || first.Family == selected.Family {
				t.Fatalf("unexpected custom selection %+v, error %v", first, err)
			}
			want.Snapshot = "20260101T000000Z"
			second, err := Resolve(request, host)
			if err != nil || second.StateFile == first.StateFile || second.Family == first.Family {
				t.Fatalf("custom recipes share state: %+v and %+v (%v)", first, second, err)
			}
			request.Mode = "upstream"
			pending, err := Resolve(request, host)
			assertErrorCode(t, err, MissingBuilder)
			if pending.Kind != GitHub || pending.Source != nil || pending.StateFile != "" {
				t.Fatalf("upstream selected local Ubuntu data: %+v", pending)
			}
		})
	}
}

func TestResolveMacOS(t *testing.T) {
	host := Host{"darwin", "arm64"}
	request := Request{Backend: "tart", Image: "macos", Arch: "arm64", Profile: "macos-26", ImageRef: hostXcodeRef, AppleToolchain: "ios"}
	custom, err := Resolve(request, host)
	if err != nil || custom.Kind != HostXcode || custom.StateFile != hostXcodeRef[len("local:"):]+"-state.json" {
		t.Fatalf("unexpected Host Xcode selection %+v, error %v", custom, err)
	}

	request.Mode = "upstream"
	_, err = Resolve(request, host)
	assertErrorCode(t, err, MissingLocalInput)
	request.ImageRef = upstreamTartRef
	upstream, err := Resolve(request, host)
	if err != nil || upstream.Kind != GitHub || upstream.AppleToolchain != "ios" ||
		upstream.Family == custom.Family || upstream.StateFile == custom.StateFile {
		t.Fatalf("unexpected upstream selection %+v, error %v", upstream, err)
	}
	request.Mode, request.Profile = "", ""
	legacy, err := Resolve(request, host)
	if err != nil || legacy.Family != upstream.Family || legacy.StateFile != upstream.StateFile {
		t.Fatalf("old import lost its recipe identity: %+v, error %v", legacy, err)
	}
	request.ImageRef = macos.ImageRef
	stock, err := Resolve(request, host)
	if err != nil || stock.Kind != LegacyTart || stock.StateFile != "state.json" || stock.ChannelPlatform != "darwin/arm64" {
		t.Fatalf("unexpected legacy selection %+v, error %v", stock, err)
	}
	_, err = Resolve(request, Host{"linux", "arm64"})
	assertErrorCode(t, err, IncompatibleHost)
	request.ObserveOnly = true
	if _, err := Resolve(request, Host{"linux", "arm64"}); err != nil {
		t.Fatalf("legacy observer changed behavior: %v", err)
	}
}

func TestResolveKnownUnsupportedAndUnknown(t *testing.T) {
	host := Host{"linux", "amd64"}
	known, err := Resolve(Request{Backend: "qemu", Profile: "windows-latest", Arch: "amd64"}, host)
	assertErrorCode(t, err, MissingBuilder)
	if known.Profile != "windows-2025-vs2026" || known.Kind != GitHub {
		t.Fatalf("known Windows profile did not select GitHub: %+v", known)
	}
	_, err = Resolve(Request{Backend: "qemu", Profile: "windows-2099", Arch: "amd64"}, host)
	assertErrorCode(t, err, UnknownProfile)
	_, err = Resolve(Request{Backend: "qemu", Profile: "ubuntu-24.04-arm", Arch: "arm64"}, host)
	assertErrorCode(t, err, IncompatibleHost)
}

func assertErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var resolution *Error
	if !errors.As(err, &resolution) || resolution.Code != code {
		t.Fatalf("error %v, want resolution status %q", err, code)
	}
}
