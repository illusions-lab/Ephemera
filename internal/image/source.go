// Package image assembles and caches validated runner VM disks.
package image

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const Ubuntu2604 = "ubuntu-26.04"

type Platform struct {
	Tag  string
	Arch string
}

func (p Platform) String() string { return p.Tag + "/" + p.Arch }

func (p Platform) Validate() error {
	if !p.IsUbuntu() && p.Tag != "windows" {
		return errors.New("image tag must be ubuntu, ubuntu-26.04, or windows")
	}
	if p.Arch != "amd64" && p.Arch != "arm64" {
		return errors.New("image architecture must be amd64 or arm64")
	}
	return nil
}

type Source struct {
	Snapshot      string `yaml:"snapshot,omitempty" json:"snapshot,omitempty"`
	BaseURL       string `yaml:"base_url"`
	BaseSHA256    string `yaml:"base_sha256"`
	RunnerVersion string `yaml:"runner_version"`
	RunnerSHA256  string `yaml:"runner_sha256"`
}

func DefaultSource(p Platform) (Source, error) {
	if !supports(p) {
		return Source{}, fmt.Errorf("no verified image recipe for %s", p)
	}
	if p.Tag == Ubuntu2604 {
		source := Source{
			BaseURL:       "https://cloud-images.ubuntu.com/releases/resolute/release-20261108/ubuntu-26.04-server-cloudimg-" + p.Arch + ".img",
			BaseSHA256:    "7b90593f5532b49b7e3fe3d2743f0d1f0d822e5b07cebcd8e00c0df8069ecab9",
			RunnerVersion: "2.338.2",
			RunnerSHA256:  "baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40",
		}
		if p.Arch == "arm64" {
			source.BaseSHA256 = "cf3b8472b84e7de37cdc2d2e9a9bf82b3edf0ab97113a1422eff048f26688e2f"
			source.RunnerSHA256 = "670adb2f268fe21dcbb58b3db0e0aa9d5b3bddfe2c651481336e561ff86de945"
		}
		return source, nil
	}
	if p.Arch == "arm64" {
		return Source{BaseURL: "https://cloud-images.ubuntu.com/releases/noble/release-20260826/ubuntu-24.04-server-cloudimg-arm64.img",
			BaseSHA256:    "afa139bac6f2629c1e1f2f8f34215f3a9ad9779801bcb945521ba1a45016743f",
			RunnerVersion: "2.338.2", RunnerSHA256: "670adb2f268fe21dcbb58b3db0e0aa9d5b3bddfe2c651481336e561ff86de945"}, nil
	}
	return Source{
		BaseURL:       "https://cloud-images.ubuntu.com/releases/noble/release-20260826/ubuntu-24.04-server-cloudimg-amd64.img",
		BaseSHA256:    "d0fe84bb5f80853425fa6be28e2c106f30104c3cfe8611933f2e65c9b63f0e30",
		RunnerVersion: "2.338.2",
		RunnerSHA256:  "baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40",
	}, nil
}

func (p Platform) IsUbuntu() bool { return p.Tag == "ubuntu" || p.Tag == Ubuntu2604 }

func supports(p Platform) bool { return p.IsUbuntu() && (p.Arch == "amd64" || p.Arch == "arm64") }

var runnerVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func (s Source) Validate() error {
	if s.Snapshot != "" {
		if _, err := time.Parse("20060102T150405Z", s.Snapshot); err != nil {
			return errors.New("invalid Ubuntu snapshot timestamp")
		}
	}
	base, err := url.Parse(s.BaseURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || base.Path == "" {
		return errors.New("base_url must be an HTTPS image URL without credentials, query or fragment")
	}
	if !validSHA256(s.BaseSHA256) || !validSHA256(s.RunnerSHA256) {
		return errors.New("base_sha256 and runner_sha256 must each contain 64 hexadecimal characters")
	}
	if !runnerVersion.MatchString(s.RunnerVersion) {
		return errors.New("runner_version must be a numeric release version, for example 2.338.2")
	}
	return nil
}

func (s Source) runnerURL(arch string) string {
	asset := "x64"
	if arch == "arm64" {
		asset = arch
	}
	return fmt.Sprintf("https://github.com/actions/runner/releases/download/v%s/actions-runner-linux-%s-%s.tar.gz",
		s.RunnerVersion, asset, s.RunnerVersion)
}

func (s Source) normalized() Source {
	s.BaseSHA256 = strings.ToLower(s.BaseSHA256)
	s.RunnerSHA256 = strings.ToLower(s.RunnerSHA256)
	return s
}

func validSHA256(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && err == nil
}
