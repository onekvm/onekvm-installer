# OneKVM Installer

English | [简体中文](README.zh-CN.md)

Install, upgrade, or reinstall OneKVM from the device. The installer downloads or checks
a `.img`, collects first-boot settings when installing fresh, writes the matching storage, and
verifies the result. Languages: English, Simplified Chinese, and Traditional
Chinese.

## Supported devices

| Device | Architecture | Profile | Target |
| --- | --- | --- | --- |
| NanoKVM SG200x (Cube, PCIe, Lite) | `riscv64` | `nanokvm` | SD card |
| NanoKVM Pro Desk | `arm64` | `pro-sd` | SD card, written directly |
| NanoKVM Pro Desk | `arm64` | `pro-emmc` | eMMC, through recovery |

NanoKVM Pro PCIe cannot be installed yet. This repository does not include its
device tree or image. A Pro SD install needs matching SPL support. The
installer checks that before writing.

## Install

```sh
curl -fsSL onekvm.sh | sh
```

The script selects the `riscv64` or `arm64` package from the
[latest Release](https://github.com/onekvm/onekvm-installer/releases/latest),
checks its SHA-256, and starts the installer.

Use a chosen image:

```sh
curl -fsSL onekvm.sh \
  | sh -s -- install --url 'https://mirror.example/onekvm-nanokvm.img'
```

Download the installer package from another host:

```sh
curl -fsSL onekvm.sh \
  | ONEKVM_INSTALLER_RELEASE_URL=https://mirror.example/installer sh
```

The device needs Linux and these commands: `curl`, `uname`, `mktemp`, `awk`,
`sha256sum`, `tar`, `chmod`, and `rm`.

### Stable and Public Preview images

Back up your data before installation. In **GitHub Release**, choose a
**Stable** or **Public Preview** image for the device. On Pro Desk, also
check whether the image targets SD or eMMC. The installer verifies the
publisher signature and asks for confirmation before writing.

The same installer lists both channels. Use `--tag latest` for the latest
stable GitHub release alone or `--tag <tag>` for a specific release. An
explicit `--catalog` uses only the selected GitHub repositories. A local
`--image` or an explicit `--url` skips release discovery.

If the device cannot boot, keep the original SD card and write a matching
IMG to a spare card. Writing erases the selected card. Disconnect all power
sources before swapping cards.

## Installer steps

1. Choose a language.
2. With `--iam-pro`, review network and hardware use. Details show the client,
   destinations and number of conditional risks. Optional network opt-outs allow
   installation; disabling CPU, memory, storage or Linux blocks Next.
3. Choose a signed GitHub image, HTTP(S) URL, or local file (`.img`, `.img.gz`, or `.img.xz`).
4. Check the publisher signature, SHA-256, machine profile, and storage type.
5. On an existing OneKVM system, choose in-place upgrade (keep all data), keep system settings (reinstall), or fresh installation.
   A fresh install creates the administrator and sets the time zone.
6. Set Ethernet and Wi-Fi on separate pages.
7. Check the device and the selected image.
8. Confirm the target disk.
9. Write the image, verify it, then reboot now or later.

The advanced page is shown only by `install --iam-pro`, `upgrade --iam-pro`, or `prepare --iam-pro`.
It precedes image requests. Disabling Internet or image downloads requires a
local image, including when `--url` was supplied. The bootstrap download has
already happened before this page. No policy is applied to the running system.

Installed network opt-outs require a policy-aware image; older images are
rejected before writing. First boot applies IPv4/IPv6 OUTPUT and FORWARD rules
in dedicated chains, retaining existing rules. Internet off permits loopback,
private/link-local networks, link multicast and DHCP; public destinations,
including globally addressed IPv6 LANs, are blocked. LAN proxies may still relay
traffic. DNS off disables system resolution and ordinary DNS/DoT; applications
with their own DoH are outside that switch. NTP and mDNS are disabled separately.
Discovery, STUN/TURN, ACME, online updates and extension feed/install operations
are gated in their clients. Local updates and complete local extension packages
remain available. Network virtual media is provided by extensions.

Risk counts count notices, not confirmed vulnerabilities. Listed domains are
connection destinations, not evidence of malicious behavior. Exploitation requires
the stated attacker access or an actual client flaw. Hardware noise notices are
conditional side-channel risks, not confirmed leaks. Allowing TURN or ACME does
not configure or automatically enable them. Policy format and recovery:
[installed network policy](../onekvm-core/docs/network-policy.md).

The target disk is shown before it is erased. Writing clears that disk.
Wi-Fi passwords are omitted from the confirmation page, JSON output, and the
final access summary.

### Upgrade and Reinstall

| Mode | Result |
| --- | --- |
| Upgrade system (keep all data) | Writes the verified image into the inactive A/B slot and updates that slot's boot files, keeping the partition layout, system configuration, accounts, extensions, extension data, and personal files. Supports upgrading 0.1.0 and 0.2.0 systems (including legacy 32 MiB `/boot`, ext4 userdata, read-only userdata write leases, and automatic repair of legacy app-data/system directory permissions and 0.1.0 `config.json` null network lists). The target version must be the same or newer. |
| Keep system settings | Rebuilds the disk while keeping accounts, passwords, MFA, network, Wi-Fi, SSH public keys and their startup policy, video, USB, and time zone. Skips account and network setup. The image must be the same version or newer. |
| Fresh installation | Rebuilds the disk and sets up the account, time zone, and network again. |

Both reinstallation modes remove installed extensions, extension data, extension login
bindings, and personal files. External files referenced by settings, such as
custom certificates, are left in place. In-place upgrade keeps all of them and leaves the active slot unchanged until reboot.

### Devices

- NanoKVM writes the SD card. Installation prepares the current installer in RAM,
  replaces the old boot files with the image's matching FIP, kernel, and
  environment, reboots, and writes the full image from RAM. The image FIP must
  match the firmware already on the device for reinstalls. Factory installs use
  the image's FIP. Recovery keeps that FIP.
- From the factory system, Pro Desk writes an SD image directly and keeps the
  eMMC boot firmware and U-Boot environment. An eMMC image is staged first.
  The device then reboots into recovery.
- Pro reinstalls the medium it booted from. Choose the matching SD or eMMC
  image. U-Boot and its environment stay unchanged.
- Recovery checks the image and settings again, loads the full image into RAM,
  verifies the written disk, then applies the settings.
- Pro shows preparation, writing, finishing, and paused states on screen when
  the image includes early display support. Otherwise progress and errors go
  to the serial console.
- `/boot` is 128 MiB after installation.

## Commands

`onekvm-installer` with no command opens the wizard. These commands only read:

```sh
./onekvm-installer inspect
./onekvm-installer network --interface eth0
./onekvm-installer releases
./onekvm-installer releases --profile nanokvm --tag latest
./onekvm-installer verify --image /data/OneKVM.img --profile nanokvm
./onekvm-installer solution --image /data/OneKVM.img
./onekvm-installer solution --image /data/OneKVM.img --json
```

The signed image works offline with the same publisher certificates. Old unsigned images are rejected. Use a signed release for the device. For your own image, sign it at staging and point `ONEKVM_IMAGE_TRUST` to the PEM certificate bundle you prepared separately. This applies to `verify`, `install`, `prepare` and `arm`. Official builds have publisher certificates built in.

The whole decoded image must fit in staging. Direct SD installation stages in RAM. Other targets need space in userdata, then enough RAM for the complete image when installer Recovery starts. For `.img.xz`, use the `xz` command on the device or decompress on another machine and select the resulting signed `.img`.

`install`, `upgrade`, and `prepare` accept an image URL. The file is downloaded to a
temporary directory and checked like a local image:

```sh
./onekvm-installer install --url https://mirror.example/onekvm-nanokvm.img
./onekvm-installer upgrade --url https://mirror.example/onekvm-nanokvm.img
./onekvm-installer prepare --mirror https://mirror.example/onekvm-nanokvm.img
```

`inspect`, `network`, `releases`, and `verify` print JSON. `solution` checks
the current device or a local image and lists blocking problems and repairs.
A non-interactive run needs `--image`. Preview a repair before writing:

```sh
./onekvm-installer solution \
  --image /data/OneKVM.img \
  --repair pro.sd-boot.firmware \
  --json
```

An interactive repair shows its scope and asks before writing firmware.
`--lang auto|en|zh|zh-TW` selects the language. `auto` follows the system
locale.

## Development

This repository is a standalone Go project. It needs Go 1.23 or newer, `make`,
and a normal Linux shell. Dependencies are vendored. The Makefile disables the
parent Go workspace.

```sh
make help       # List targets
make build      # Build for the current architecture
make test       # Run tests and go vet
make check      # Run formatting, shell checks, tests, and vet
make release    # Build Linux riscv64 and arm64 binaries
make package    # Create dist/v<VERSION>/ release assets
```

### Publishing images

Publish a signed image as a GitHub prerelease. Use a tag with a `preview`
component such as `0.2.0-preview-r2`, or include **Public Preview** in the
release title. The installer checks up to 100 recent releases and selects
the most recently published preview for each of `nanokvm`, `pro-sd` and
`pro-emmc`. Drafts and unrelated prereleases are excluded. The stable
choice follows GitHub's latest release. The `releases` command reports
`channel` and, for GitHub assets, `release_tag` on each image.

If a target has no GitHub preview or the GitHub API is unavailable, the
installer also checks [the preview index](https://tmp-file.onekvm.org/nanokvm/preview/latest.json).
To update one entry, start with the current index. Set `IMAGE` to the
signed file and `IMAGE_URL` to its versioned HTTPS URL on the same host.
Use the same filename and replace the index atomically after upload.

```sh
python3 scripts/preview-index.py latest.json pro-sd "$IMAGE" "$IMAGE_URL"
```

### Packaging the installer

Use OpenSSL and public P-256 certificates. Each architecture trusts its
configured preview publisher in addition to the common publishers in
`IMAGE_PUBLISHER_CERTS_PEM`. A configured device trust file or explicit
`ONEKVM_IMAGE_TRUST` takes precedence over the embedded certificates.

```sh
make package \
  PREVIEW_CERT_RISCV64=/path/to/nanokvm.cert.pem \
  PREVIEW_CERT_ARM64=/path/to/nanokvm-pro.cert.pem
```

For GitHub Actions, set both repository variables `PREVIEW_CERT_RISCV64_PEM`
and `PREVIEW_CERT_ARM64_PEM` to the public PEM contents. Keep private keys
out of the build. The optional `make package-preview` target takes the same
certificate paths and also puts identical binaries in `dist/preview/` with
a mirror bootstrap script. Image releases using the same keys and format
do not require a new installer.

Cross-build for NanoKVM:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=riscv64 \
  go build -mod=vendor -trimpath \
  -o dist/onekvm-installer ./cmd/onekvm-installer
```

Machine code is in `internal/machines`. Shared install code is in
`internal/installer`. The `onekvm_test` build tag enables every machine for
host tests.

## Release

GitHub Actions checks and packages pushes and pull requests. A `v*` tag that
matches `internal/buildinfo/version.go` publishes Linux `riscv64` and `arm64`
binaries, `THIRD_PARTY_NOTICES.txt`, `SHA256SUMS`, and `onekvm.sh`.

`https://onekvm.sh` serves that script. The optional
[Cloudflare Worker](cloudflare-worker/README.md) returns it to `curl` and
redirects other clients to the project page. Requests Cloudflare marks as
China download the checksums and installer binary through the Worker.

## License

GNU General Public License v3.0. See [`LICENSE`](LICENSE).
