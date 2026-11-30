// Package imageprofile selects image recipes without performing host or image IO.
package imageprofile

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/illusions-lab/Ephemera/internal/image"
	"github.com/illusions-lab/Ephemera/internal/macos"
)

const (
	Ubuntu     = "ephemera-ubuntu"
	HostXcode  = "ephemera-host-xcode"
	GitHub     = "github-upstream"
	LegacyTart = "legacy-tart"
)

const (
	UnknownProfile    = "unknown-profile"
	MissingBuilder    = "missing-builder"
	IncompatibleHost  = "incompatible-host"
	MissingLocalInput = "missing-local-input"
	InvalidSelection  = "invalid-selection"
)

type Request struct {
	Backend, Image, Arch, Profile, Mode, ImageRef, AppleToolchain string
	Source                                                        *image.Source
	ObserveOnly                                                   bool
}

type Host struct {
	GOOS, GOARCH string
}

type Selection struct {
	Profile, Arch, Kind, Family, StateFile, ChannelPlatform, ImageRef, AppleToolchain string
	Source                                                                            *image.Source
	RequiredHost                                                                      Host
}

// Error describes why a recipe cannot be selected or prepared.
type Error struct {
	Code, Profile, Detail string
}

func (e *Error) Error() string { return fmt.Sprintf("image profile %q: %s", e.Profile, e.Detail) }

var localTart = regexp.MustCompile(`^local:(apple-macos|github-macos26)-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var ociTart = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(:[0-9]+)?/[a-z0-9][a-z0-9._/-]*@sha256:[a-f0-9]{64}$`)

// Resolve returns the intended recipe even when a known profile cannot yet be prepared.
func Resolve(request Request, host Host) (Selection, error) {
	name, arch := canonicalProfile(request)
	selected := Selection{Profile: name, Arch: arch}
	fail := func(code, detail string) (Selection, error) {
		return selected, &Error{Code: code, Profile: name, Detail: detail}
	}
	if request.Mode != "" && request.Mode != "default" && request.Mode != "upstream" {
		return fail(InvalidSelection, "vm.recipe must be default or upstream")
	}
	if !knownProfile(name, arch) {
		return fail(UnknownProfile, fmt.Sprintf("unknown profile or unsupported architecture %q", arch))
	}
	if request.Mode != "upstream" {
		switch name {
		case "ubuntu-24.04", image.Ubuntu2604:
			selected.Kind = Ubuntu
		case "macos-26":
			selected.Kind = HostXcode
		}
	}
	if selected.Kind == "" {
		selected.Kind = GitHub
	}

	legacyTart := request.Mode == "" && request.Profile == "" && request.Backend == "tart"
	if legacyTart {
		switch {
		case strings.HasPrefix(request.ImageRef, "local:github-macos26-"):
			selected.Kind = GitHub
		case !strings.HasPrefix(request.ImageRef, "local:apple-macos-"):
			selected.Kind = LegacyTart
		}
	}
	selected.Family = name + "/" + arch + "/" + selected.Kind

	if selected.Kind == GitHub && name != "macos-26" {
		return fail(MissingBuilder, "GitHub upstream build adapter is not available")
	}

	if name == "ubuntu-24.04" || name == image.Ubuntu2604 {
		selected.RequiredHost = Host{GOOS: "linux", GOARCH: arch}
		if request.Backend != "qemu" || host.GOOS != "linux" || host.GOARCH != arch {
			return fail(IncompatibleHost, "requires a Linux host with QEMU and a matching architecture")
		}
		tag := name
		if name == "ubuntu-24.04" {
			tag = "ubuntu"
		}
		if request.Source != nil {
			source := *request.Source
			selected.Source = &source
			payload, _ := json.Marshal(source)
			fingerprint := fmt.Sprintf("%x", sha256.Sum256(payload))
			selected.Family += "/" + fingerprint
			selected.StateFile = name + "-" + arch + "-custom-" + fingerprint + "-state.json"
		} else {
			source, err := image.DefaultSource(image.Platform{Tag: tag, Arch: arch})
			if err != nil {
				return selected, err
			}
			selected.Source = &source
			selected.ChannelPlatform = "linux/" + arch
			selected.StateFile = "state.json"
			if name == image.Ubuntu2604 {
				selected.ChannelPlatform = "linux/" + name + "/" + arch
				selected.StateFile = name + "-" + arch + "-state.json"
			}
		}
		return selected, nil
	}

	selected.RequiredHost = Host{GOOS: "darwin", GOARCH: "arm64"}
	if request.Backend != "tart" || (!(legacyTart && request.ObserveOnly) && (host.GOOS != "darwin" || host.GOARCH != "arm64")) {
		return fail(IncompatibleHost, "requires an Apple Silicon macOS host with Tart")
	}
	if !validTartInput(selected.Kind, request.ImageRef, request.AppleToolchain) {
		switch selected.Kind {
		case GitHub:
			return fail(MissingLocalInput, "supply a local:github-macos26-* image prepared by the pinned GitHub build script")
		case HostXcode:
			return fail(MissingLocalInput, "supply a local:apple-macos-* image and select macOS or iOS SDK verification")
		default:
			return fail(MissingLocalInput, "supply a Tart image pinned by its OCI digest")
		}
	}

	selected.ImageRef, selected.AppleToolchain = request.ImageRef, request.AppleToolchain
	if localName, ok := strings.CutPrefix(request.ImageRef, "local:"); ok {
		selected.Family += "/" + localName
		selected.StateFile = localName + "-state.json"
	} else if request.ImageRef == macos.ImageRef {
		selected.StateFile = "state.json"
		selected.ChannelPlatform = "darwin/arm64"
	} else {
		fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(request.ImageRef)))
		selected.Family += "/" + fingerprint
		selected.StateFile = "tart-custom-" + fingerprint + "-state.json"
	}
	return selected, nil
}

func validTartInput(kind, ref, toolchain string) bool {
	switch kind {
	case GitHub:
		return localTart.MatchString(ref) && strings.HasPrefix(ref, "local:github-macos26-")
	case HostXcode:
		return localTart.MatchString(ref) && strings.HasPrefix(ref, "local:apple-macos-") && (toolchain == "macos" || toolchain == "ios")
	default:
		return ociTart.MatchString(ref)
	}
}

func canonicalProfile(request Request) (string, string) {
	name, arch := request.Profile, request.Arch
	if name == "" {
		name = request.Image
	}
	if profile, profileArch, ok := strings.Cut(name, "/"); ok {
		if arch != "" && arch != profileArch {
			return profile, ""
		}
		name, arch = profile, profileArch
	}
	switch name {
	case "ubuntu":
		name = "ubuntu-24.04"
	case "ubuntu-latest":
		name = image.Ubuntu2604
	case "macos", "macos-latest", "macos-26-xlarge":
		name = "macos-26"
	case "windows-2025", "windows-latest":
		name = "windows-2025-vs2026"
	case "windows-11-vs2026-arm":
		name = "windows-11-arm"
	case "macos-26-large", "macos-latest-large":
		name = "macos-26-intel"
	case "macos-15-large":
		name = "macos-15-intel"
	case "macos-15-xlarge":
		name = "macos-15"
	case "xcode-27-xlarge":
		name = "xcode-27"
	}
	if strings.HasPrefix(name, "ubuntu-") && strings.HasSuffix(name, "-arm") {
		name = strings.TrimSuffix(name, "-arm")
		if arch == "" {
			arch = "arm64"
		} else if arch != "arm64" {
			return name, ""
		}
	}
	return name, arch
}

func knownProfile(name, arch string) bool {
	switch name {
	case "ubuntu-22.04", "ubuntu-24.04", image.Ubuntu2604, "windows":
		return arch == "amd64" || arch == "arm64"
	case "ubuntu-slim", "macos-15-intel", "macos-26-intel", "windows-2022", "windows-2025-vs2026":
		return arch == "amd64"
	case "xcode-27", "macos-14", "macos-15", "macos-26", "windows-11-arm":
		return arch == "arm64"
	default:
		return false
	}
}
