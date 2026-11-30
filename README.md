# Ephemera

**Self-hosted GitHub Actions runners in disposable VMs.**

[![CI](https://github.com/illusions-lab/Ephemera/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/illusions-lab/Ephemera/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/illusions-lab/Ephemera)](https://github.com/illusions-lab/Ephemera/releases/latest)

Ephemera connects to GitHub through a GitHub App and Runner Scale Sets. Each job gets a fresh VM from a pinned image on your Ubuntu host or Apple Silicon Mac. Ephemera starts the official Runner, limits concurrency, and removes the VM and writable disk when the job finishes.

[Install on Linux](#linux) · [Install on macOS](#macos) · [Architecture](ARCHITECTURE.md) · [Contribute](CONTRIBUTING.md)

## Quick Start

### Linux

**Recommended AMD64 hardware:** A 10th-generation Intel Core i5 or newer with 32 GB of RAM. For production, run the host directly on the hardware with KVM enabled.

| Host OS | Validation status |
| --- | --- |
| Ubuntu Server 24.04 LTS | Validated on AMD64 and ARM64. |
| Ubuntu Server 26.04 LTS | AMD64 test target, including a virtualized host with nested KVM. End-to-end acceptance is pending. |

Linux job VMs can use the Ubuntu 24.04 or 26.04 base build for the host architecture. For a virtualized test host, expose nested KVM to the host VM and give the Ephemera service access to `/dev/kvm`. Debian and Red Hat Enterprise Linux have yet to be validated as runner hosts.

Install the [image build tools](#runner-images-and-readiness) for your architecture before enabling job execution. If the latest release has no archive for your architecture, [install a candidate from source](#install-a-candidate-from-source).

```sh
curl -fsSL https://github.com/illusions-lab/Ephemera/releases/latest/download/install.sh -o install.sh &&
  sudo bash install.sh
```

The installer opens setup on a fresh interactive install. If you closed it or installed without a terminal, run `sudo ephe setup`. Open the setup link, create and install the GitHub App on your organization or repository, verify it in the browser, then return to the terminal to save the configuration and start the service.

```sh
ephe status
sudo ephe doctor
```

### macOS

**Recommended host:** An Apple M2 or newer with at **least 16 GB of memory**, running macOS 26 or newer. An M4 with 32 GB is ideal.

**Do not use a Mac mini with less than 16 GB of memory.** My host is an M2 Mac mini with 8 GB of memory. Tart refuses to run on machines with less than 4 GB, so I can only run one runner at a time. It’s very slow.

**Xcode is required for macOS and iOS build jobs.** The task VM must contain
the full Apple Xcode application and the SDKs your build needs. If you are
building the image by copying Xcode from the host, first install the required
version of [Apple Xcode](https://developer.apple.com/xcode/resources) on the
host, then run the installer with `--host-xcode auto` or
`--host-xcode /path/to/Xcode.app` to check it before activation.
See the [Xcode image preparation steps](packaging/macos/official-runner-image-trial.md#trial-with-an-installed-apple-xcode)
for copying it into and validating it inside the VM. An existing, verified
image with Xcode can be used without installing Xcode on the host.

Open Terminal as the account that will run Ephemera. The latest public release may lack a macOS bundle. If its assets do not include `install-macos.sh`, [install a candidate from source](#install-a-candidate-from-source).

```sh
curl -fsSL https://github.com/illusions-lab/Ephemera/releases/latest/download/install-macos.sh -o install-macos.sh &&
  /bin/bash install-macos.sh
```

Follow the GitHub App setup prompts. The installer prints how to add `ephe` to your PATH if needed.

```sh
ephe status
ephe doctor
```

See the [macOS installation guide](packaging/macos/README.md) for dedicated-server power settings, upgrades, and recovery.

### Windows hosts

Windows hosts are outside Ephemera's support scope and roadmap. In our tests on the same hardware, Windows delivered noticeably lower throughput than Linux. Use Ubuntu or Apple Silicon macOS as the host. Windows guest VMs on Linux are planned.

### Run a test workflow

During initial setup, choose whether to observe or execute jobs, the maximum runner
count, and the VM image and resources. Confirm the GitHub connection with
`ephe status` and use a **dedicated test Scale Set** for
[execution acceptance](#test-qemu-execution). To change the mode later, use
`ephe config` and apply through `ephe config apply` (with `sudo` on Linux).

The setup wizard asks for a GitHub runner group (default: `Default`) and
optional extra labels. Ephemera registers the Scale Set name, `self-hosted`,
and the guest OS and architecture labels. Set your workflow's `runs-on` to
the Scale Set name shown by `ephe status` to target that specific set.
If `github.labels` is absent, Ephemera preserves existing extra labels.
If it is present, it defines the extra labels, and an empty list removes them.

### Runner pools

On Linux, `runner_pools` lets one installation use multiple supported Ubuntu
versions on the host architecture. Set a distinct `scale_set_name` and
`max_concurrent` for each pool. The configured Scale Set name selects that
pool explicitly. The generic target `ephemera-ubuntu-amd64` (or
`ephemera-ubuntu-arm64`) selects the highest executing Ubuntu version for that
architecture. Set `github.route_prefix` to give a test deployment its own
generic target. If that pool is full, generic jobs wait. A pool marked
`prepare_only` can be built and cached without taking jobs.

If the generic target already exists as the name of a different Scale Set,
configuration apply reports the conflict before changing routing. Resolve the
name conflict in GitHub and configure the old pool with its version-specific
name before retrying.

Use `ephe image list` to inspect cached storage and compare saved and active
pools. `ephe image select <image>` stages a pool change. It takes effect after
`ephe config apply`. `ephe image rollback --pool <id>` targets new jobs in one
pool. `ephe image prune --dry-run` previews verified, retired QEMU images in
private update caches. Shared, custom, and unverified cache entries are retained.

### VM resources and storage

The setup wizard and **VM and images** in `ephe config` show an estimated runner
capacity before saving. Runner admission uses the configured concurrency and
current disk space, including reservations for VMs that are starting. The
operating system and VM backend manage memory. Guest memory remains configured
by `vm.memory_mib`. Existing `vm.host_reserve_mib` and
`vm.memory_oversubscribe_mib` entries are accepted for compatibility.

| Setting | Behavior |
| --- | --- |
| `vm.disk_gib` | QEMU defaults to 12 GiB. Tart defaults to the image size. An explicit Tart size grows a disposable preparation clone, verifies the APFS data volume, and leaves the source image intact. Use a compatible pre-sized image if APFS cannot grow with its existing recovery layout. |
| `vm.host_disk_reserve_gib` | Disk space kept free on the VM data filesystem. The default is 5 GiB. |
| `vm.data_dir` | Absolute path for VM resources. Tart keeps its local images and cache in this directory as well. On QEMU, recovery records stay in the standard state directory. |
| `vm.image_cache_dir` | Separate absolute path for the QEMU image cache. |
| `vm.extra_retained_images` | Number of additional retired images to keep beyond the active and rollback images. Defaults to zero. |
| `vm.prune_on_disk_pressure` | Automatically reclaim eligible old images when queued work cannot start because the VM filesystem lacks space. The first-run wizard asks and defaults to Yes. Existing and manually configured installations opt in with `true`. |
| `vm.cache_max_gib` | Optional soft size budget for prepared images. It limits extra retention and preserves active, rollback and in-use images even if they exceed the budget. Zero means unlimited extra retention by size. |

Under disk pressure, Ephemera tries the oldest retired prepared images first and
checks actual free space between removals. If more space is needed, it can evict
the previous prepared image if it can be rebuilt. Active images, images used by
VMs, the bundled fallback, and local Tart sources are protected. A prepared cache
on a different filesystem cannot free space for a pending VM start.

Create custom storage directories with mode `0700` under the Ephemera service
account before applying. Images are prepared in the new location. A local Tart
source and its verification receipt must already be in the selected Tart home.
Existing images and VM data are not migrated automatically.

After applying routing changes, Ephemera reads the registered labels back
from GitHub. If GitHub still omits a label after reapplying, choose a new Scale
Set name in `ephe config` and apply it. The old Scale Set stays registered.

`ephe status` shows how many additional VMs can start now, the configured
runner limit and VM storage budget.
`ephe doctor` distinguishes a temporary capacity limit from a VM configuration
that exceeds the host's total memory.

Changing the runner group selects or creates a Scale Set in the new group.

```yaml
name: Ephemera smoke test
on: workflow_dispatch

jobs:
  smoke:
    runs-on: ephemera-ubuntu-amd64
    steps:
      - run: uname -sm
```

Use `ephe status --watch` to follow job intake, VM startup, and cleanup.

## How it works

```mermaid
flowchart LR
    Job[GitHub Actions job] --> ScaleSet[Runner Scale Set]
    ScaleSet --> Daemon[Ephemera daemon]
    Image[Pinned guest image] --> VM[Disposable runner VM]
    Daemon -->|Provision when a slot is free| VM
    VM -->|Run job and report result| Cleanup[Remove VM and runner registration]
```

With execution enabled, `ephemerad` provisions a VM when there is job demand and a runner slot is free. The guest starts the official GitHub Actions Runner with a just-in-time configuration. After the job finishes, Ephemera removes the VM and its writable state and reconciles the runner registration.

The [architecture document](ARCHITECTURE.md#runner-execution-design) covers scheduling, VM backend contracts, and restart recovery.

## Configuration and operation

| | Linux | macOS |
| --- | --- | --- |
| Configuration | `/etc/ephemera/config.yaml` | `~/Library/Application Support/Ephemera/config.yaml` |
| Edit without restarting | `sudo ephe config` | `ephe config` |
| First setup | `sudo ephe setup` | `ephe setup` |
| Apply saved configuration | `sudo ephe config apply` | `ephe config apply` |
| Diagnostics | `sudo ephe doctor` | `ephe doctor` |
| Service logs | `sudo journalctl -u ephemera.service -f` | `tail -F "$HOME/Library/Logs/Ephemera/daemon.log"` |

The configuration editor opens over SSH and groups settings under Runner,
VM and images, and GitHub connection. Review and save your edits, then apply
them when you are ready. On macOS, use the following commands as the service
account. On Linux, add `sudo` to the first two commands.

```sh
ephe config
ephe config apply
ephe status
ephe ps
```

Use `ephe config validate` to check the saved YAML. Use
`ephe config apply --yes` to confirm explicitly in scripts or over SSH
without a terminal. Application checks the candidate and waits for local
jobs before restarting. Until then, ordinary service restarts keep using
the active snapshot. On Linux, the first upgrade to this layout establishes
the active baseline from the existing configuration and private key.

If activation fails, Ephemera restores the previous local service and
keeps the saved draft. Correct it in `ephe config`, then apply again. A
Scale Set or labels already written to GitHub may persist after local rollback.

`ephe ps` lists the local runner VMs that are starting, waiting, executing,
or finishing. Use `ephe ps -a` to include VM cleanup and pending GitHub
deregistration, or `ephe ps -q` for one complete instance ID per line.

On Linux, systemd-journald rotates and prunes service logs according to the host
policy. It stores persistent journals under `/var/log/journal` and volatile
journals under `/run/log/journal`. Upstream defaults limit shared journal use to
10% of the filesystem, capped at 4 GiB, subject to available space and local
configuration. See [journald.conf](https://www.freedesktop.org/software/systemd/man/latest/journald.conf.html).

On macOS, Ephemera rotates the service log at 10 MiB, keeps up to five gzip
archives, and prunes archives older than 14 days when opening or rotating the
log. After upgrading, logs from older versions can still be read at
`~/Library/Application Support/Ephemera/logs/daemon.log`.

`ephe status` shows the service, GitHub connection, intake mode, the effective GitHub group and labels, pending configuration changes, and latest job counts. Use `--watch` for continuous updates and `--json` for scripts. Together they emit one JSON object per refresh. If the daemon socket is unavailable, the CLI reports the supervisor state and marks live data as unavailable.

`ephe doctor` checks configuration, GitHub App access, Scale Set connectivity and labels, and the selected VM backend. On Linux it also checks the image cache, QEMU/KVM, and disk space. It never claims jobs or creates a Scale Set.

### GitHub App setup

Enter your organization name, `owner/repository`, or a full GitHub URL in the wizard. Ephemera suggests an App name using the host name and a short numeric suffix. Set the Scale Set name under **Advanced settings**. The browser walks through App creation, installation, and verification. After saving, the terminal shows the verified App and installation details.

On Linux, headless setup can provide a temporary Cloudflare Quick Tunnel link with SSH forwarding as an alternative. The tunnel closes when setup finishes, is canceled, or times out. If you already have an App, run setup with `--existing-app` and provide its IDs and PEM path.

### Automatic runner image updates

Interactive setup asks whether to enable runner image updates and defaults to
Yes. For unattended setup, set `runner.image_auto_update: true` explicitly.
The daemon checks the stable channel in execution mode for the built-in image
sources. A customer-provided image source stays pinned. Hosts prepare approved
recipes locally and switch the image used by new VMs after verification. Running
jobs keep their original image. Turning updates off keeps the currently selected
image. Use `ephe status` or `ephe status --json` to inspect the selection and
rollback reason.

The [image channel workflow](.github/workflows/image-channel.yml) publishes the
stable manifest independently of the daemon release. It requires these
GitHub Actions settings before the first production run.

- Set repository variable `IMAGE_MIN_VERSION` to the first published daemon
  version that supports the channel. Restrict the `image-candidates`,
  `image-acceptance`, and `image-publish` environments to the main branch.
  Restrict direct writes to the `image-channel` branch to the CI publisher.
- Register isolated self-hosted runner groups restricted to the image-channel
  workflow and label the three hosts `ephemera-image-linux-amd64`,
  `ephemera-image-linux-arm64`, and `ephemera-image-macos-arm64`. Install the
  normal QEMU/KVM or pinned Tart dependencies, plus `gh` and `jq`. Run the Mac
  host runner from a dedicated logged-in user session with pinned Tart on
  PATH and no installed Ephemera Tart binding under that account.
- Set `EPHE_IMAGE_TEST_CONFIG`, `EPHE_IMAGE_TEST_KEY`,
  `EPHE_IMAGE_TEST_CACHE`, and `EPHE_IMAGE_TEST_SCALE_SET` in each host runner's
  environment. Provision a distinct test Scale Set per host with execution and
  image updates enabled and at least two concurrent runners. Each Scale Set
  must be visible to the repository's acceptance workflow. Keep its GitHub App
  key private to the host and reserve the test Scale Sets for this workflow.

### GitHub runner catalog

Setup displays the full [GitHub-hosted runner catalog](https://github.com/actions/runner-images#available-images)
bundled with the installed release. It lists images that can run on the
current host first, with a reason shown for each unavailable entry. Use
`ephe image available` to list eligible images, or
`ephe image available --all` to include unavailable entries and their
requirements.

For a new setup, Ephemera preselects an eligible GitHub default. In the
current catalog, `ubuntu-latest` selects Ubuntu 26.04 on Linux AMD64.
Linux ARM64 follows the same Ubuntu release when its native image is
available. You can select other eligible versions or prepare several
images. Existing pools keep their saved selections.

The [catalog sync workflow](.github/workflows/runner-catalog.yml) checks
upstream daily and can also be run manually. When GitHub adds or removes an
image or changes a default label, it opens or updates a pull request.
Merging that pull request updates the catalog bundled with the next release.
Catalog updates do not install new build backends.

If the repository disallows pull request creation with `GITHUB_TOKEN`,
provide a repository-scoped `RUNNER_CATALOG_TOKEN` with Contents and Pull
requests write permissions for the sync workflow.

### Runner images and readiness

**Image source policy.** For macOS and Linux guests, use the official GitHub
[`actions/runner-images`](https://github.com/actions/runner-images) repository
as the source of the image build recipe. Pin the upstream revision and build
the golden image on the machine that will run the VMs. Third-party prebuilt
images and third-party image recipes are prohibited. macOS deployments may
use an Apple IPSW and the single Apple Xcode build installed on the deployment
Mac. This host-Xcode profile has its own build receipt and acceptance tests.
OS installation media
and vendor tools required by the GitHub recipe must come from their official
publishers.

The base recipes listed below predate this policy. The
[official image trial](packaging/macos/official-runner-image-trial.md)
tracks validation before those defaults can be migrated.

| Guest image | Architecture | Base image and backend |
| --- | --- | --- |
| Ubuntu 24.04 (`ubuntu-24.04`) | AMD64 | Ubuntu cloud image, QEMU/KVM on a matching Linux host |
| Ubuntu 24.04 (`ubuntu-24.04-arm`) | ARM64 | Ubuntu cloud image, QEMU/KVM on a matching Linux host |
| Ubuntu 26.04 (`ubuntu-26.04`) | AMD64 | Ubuntu cloud image, QEMU/KVM on a matching Linux host |
| Ubuntu 26.04 (`ubuntu-26.04-arm`) | ARM64 | Ubuntu cloud image, QEMU/KVM on a matching Linux host |
| macOS Tahoe | ARM64 | Digest-pinned Cirrus Labs Tart image, Tart on Apple Silicon |
| Windows | AMD64 planned | QEMU on Linux |

GitHub publishes its hosted image catalog, build definitions, and provisioning scripts in [`actions/runner-images`](https://github.com/actions/runner-images). It publishes the official Runner packages used by Ephemera in [`actions/runner`](https://github.com/actions/runner/releases).

On Linux, Ephemera uses its own image recipe for the host architecture. It downloads and verifies the pinned Ubuntu cloud image and GitHub Runner package, runs the dependency installer bundled with the Runner, and assembles and boot-tests a QCOW2 base disk for job VMs. On macOS, Tart pulls the pinned base image, and Ephemera prepares it with the official macOS ARM64 Runner before cloning it for jobs.

Install the Linux image tools for the host architecture:

```sh
# AMD64
sudo apt install qemu-system-x86 qemu-utils guestfs-tools cloud-image-utils
# ARM64
sudo apt install qemu-system-arm qemu-efi-aarch64 qemu-utils guestfs-tools cloud-image-utils
```

After installation, run `sudo ephe image prepare` to build or verify the selected image as the service account. If a previous version created a root-owned default cache, run `sudo ephe image migrate-cache` to drain, repair ownership, and resume the service. Linux caches validated disks under `/var/lib/ephemera/image` and uses copy-on-write overlays for jobs. See [VM resources and storage](#vm-resources-and-storage) to configure guest disk size. Tart execution prepares a local base with a verified runner before activation, and job VMs clone that base. To change source pins, update `image.ubuntu.amd64` or `image.ubuntu.arm64` in the [example configuration](configs/ephemera.example.yaml). If libguestfs stalls on a nested host, try `LIBGUESTFS_BACKEND_SETTINGS=force_tcg` for image preparation. Job execution still requires KVM.

The Ubuntu entries in this table use Ephemera base builds. In `runner_pools`, set `image: ubuntu-26.04` and `arch: amd64` or `arm64` to select 26.04. The `ubuntu` image tag selects 24.04. Each release uses its own automatic update entries and rollback state. The 26.04 base build uses Canonical's cloud image and GitHub's Runner package. The full GitHub provisioning recipe is tracked separately below. See the [official image catalog](https://github.com/actions/runner-images#available-images) for GitHub's hosted tool inventory.

## Upgrades and unattended installation

On Linux, staged updates leave the current service running until you apply them:

```sh
ephe update --check
sudo ephe update
sudo ephe update --apply
```

Apply drains active local jobs before switching the daemon. The terminal lists the repository, workflow run, job, and runner for each local VM. Waiting is the default, including with redirected input. Use `sudo ephe service stop` or `sudo ephe service restart` on Linux, and run the same commands as the LaunchAgent owner on macOS.

To move from a release that predates drain support, stage the update, let active jobs finish during a maintenance window, then stop the old service through systemd or launchd. On Linux, apply the staged upgrade with `sudo /opt/ephemera/staged/install.sh --update --apply`. On macOS, rerun the installer after unloading the old LaunchAgent.

The installer verifies the release checksum and restores the previous version and service state if activation fails. Configuration, credentials, and the image cache are retained. The installer accepts `--version TAG` for a pinned release and `--bundle DIR` for an offline bundle.

For unattended Linux installation with an existing App:

```sh
sudo bash scripts/install.sh --non-interactive \
  --config /path/to/config.yaml --github-app-key /path/to/github-app.pem
```

On upgrades, omit the configuration and key paths to reuse the installed files. If the first installation saved those files but failed to start the service, rerun with the same inputs after fixing the startup problem.

On macOS, rerun the installer to upgrade. See the [macOS guide](packaging/macos/README.md) for unattended setup and activation rollback.

## Build and test

Run `make` for available targets and `make check` for the standard Go, shell, and configuration checks. Use `make build` to build the local CLI and daemon in `bin/`.

### Install a candidate from source

On an Ubuntu host with Go and Make installed, build and install for the host architecture:

```sh
make bundle-linux LINUX_ARCH=arm64  # use amd64 on x86-64
sudo bash scripts/install.sh --bundle bin/bundle
```

On Apple Silicon, run `make bundle-macos`. Follow the [local bundle instructions](packaging/macos/README.md) to install the matching pinned Tart dependency, then run:

```sh
/bin/bash scripts/install-macos.sh --bundle bin/macos-bundle
```

To exercise the browser setup against a test GitHub organization or repository without installing a service:

```sh
go run ./cmd/ephemera setup --local-dir "$(mktemp -d)"
```

The wizard creates a real GitHub App when you confirm it on GitHub and saves credentials in the printed directory. Delete the test App and remove the test credentials when finished.

### Test QEMU execution

Use a Linux KVM host and dedicated test Scale Set for each architecture. The packaged service runs as `ephemera` and keeps instance records, overlays, and private bootstrap data under `/var/lib/ephemera/instances`. Give the service account access to KVM and the image cache, and isolate the management network from guest traffic.

Dispatch the [dedicated Scale Set acceptance workflow](.github/workflows/execution-acceptance.yml) with `guest_os=linux`, the matching `arch`, and the Scale Set label. Set `runner.max_concurrent: 2` for the overlap case. Follow the [macOS acceptance steps](packaging/macos/README.md) for Tart.

1. Run one job, then repeat with overlapping jobs. Check that runner names, instance IDs, and boot IDs differ.
2. Exercise a startup or registration failure. Restore the dependency and verify retry and cleanup.
3. Test both a graceful restart and an abrupt daemon exit during a job. Check that recovery removes leftover resources before intake resumes and that a subsequent job completes.
4. Exercise a transient cleanup failure. Confirm the instance keeps its slot until cleanup succeeds.
5. Confirm the base image is unchanged and GitHub has no stale runner registrations.

Record the candidate commit, daemon version, Scale Set label, and workflow run for each platform. GitHub Actions runs builds and installation checks in the CI workflow. Ubuntu VM acceptance runs independently on pushes and pull requests. The release workflow also calls it before publishing. The Release workflow starts after successful CI on the same main commit and verifies the packaged and public assets. To retry an existing tag, use the Release workflow’s `retry_tag` input on main.

For a disposable Linux installer smoke test, use `make vm-test DEBIAN_IMAGE=... DEBIAN_SHA512=...` with a versioned Debian genericcloud AMD64 QCOW2 and its SHA-512. `make vm-debug` retains the test VM and prints its SSH command.

## Roadmap

### Implemented

- [x] GitHub App authentication, Scale Set job intake, and configurable concurrency
- [x] Ubuntu 24.04 image preparation, caching, and offline boot verification on AMD64 and ARM64
- [x] QEMU/KVM job VMs with copy-on-write disks, automatic cleanup, and crash recovery
- [x] Apple Silicon installer, Tart guest bootstrap, and native CI checks

### Live acceptance

- [ ] Validate installation, runner image preparation, `ephe doctor`, and a real GitHub Actions job on an Ubuntu Server 26.04 LTS AMD64 host with nested KVM.
- [ ] Run jobs on a dedicated GitHub Scale Set with Ubuntu 24.04 and 26.04 QEMU/KVM guests on AMD64 and ARM64
- [ ] Run jobs and verify crash recovery on a dedicated GitHub Scale Set with macOS ARM64 Tart guests

### Planned

- [ ] Build and validate Ubuntu 26.04 job images from the official GitHub runner image recipe on AMD64 and ARM64.
- [ ] Windows AMD64 guest image preparation and boot verification on Linux
- [ ] Remote host agents and multi-host scheduling
- [ ] Runner pools
- [ ] Optional VM snapshot and restore acceleration

## License

[Apache License 2.0](LICENSE)
