package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const MinRootSlotSectors = int64(128 * MiB / 512)

// SlotState describes the active and inactive A/B rootfs slots on an installed
// OneKVM device.
type SlotState struct {
	CurrentSlot    string `json:"current_slot"`
	TargetSlot     string `json:"target_slot"`
	CurrentDevice  string `json:"current_device"`
	TargetDevice   string `json:"target_device"`
	TargetSectors  int64  `json:"target_sectors"`
	CurrentVersion string `json:"current_version,omitempty"`
	CurrentBuild   string `json:"current_build,omitempty"`
}

// UpgradeResult summarizes an in-place A/B upgrade.
type UpgradeResult struct {
	FromSlot     string              `json:"from_slot"`
	ToSlot       string              `json:"to_slot"`
	TargetDevice string              `json:"target_device"`
	BuildID      string              `json:"build_id"`
	Permissions  PermissionFixReport `json:"permissions"`
	Access       AccessInfo          `json:"access"`
}

// SlotUpgrader is implemented by machines that support in-place A/B slot
// upgrades from a signed OneKVM system image while preserving userdata.
type SlotUpgrader interface {
	ProbeSlots(root string, d Device) (SlotState, error)
	UpgradeSlot(ctx context.Context, root string, d Device, slots SlotState, imageFile *os.File, info Image, report Reporter) error
}

// SupportsUpgrade reports whether the target device supports in-place A/B
// upgrade.
func SupportsUpgrade(d Device) bool {
	if !d.Reinstall {
		return false
	}
	machine, err := MachineFor(d.Profile)
	if err != nil {
		return false
	}
	_, ok := machine.(SlotUpgrader)
	return ok
}

// ProbeSlots resolves the active and inactive A/B slots for an installed device.
func ProbeSlots(root string, d Device) (SlotState, error) {
	if !d.Reinstall {
		return SlotState{}, fmt.Errorf("in-place upgrade requires an installed OneKVM system")
	}
	machine, err := MachineFor(d.Profile)
	if err != nil {
		return SlotState{}, err
	}
	upgrader, ok := machine.(SlotUpgrader)
	if !ok {
		return SlotState{}, fmt.Errorf("in-place upgrade is unavailable for %s", d.Profile)
	}
	return upgrader.ProbeSlots(root, d)
}

// ProbeABSlots resolves the standard 4-partition A/B layout (p1 boot, p2 root
// A, p3 root B, p4 userdata) shared by NanoKVM and NanoKVM Pro.
func ProbeABSlots(root string, d Device) (SlotState, error) {
	if root == "" {
		root = "/"
	}
	if !d.Reinstall || d.Disk == "" {
		return SlotState{}, fmt.Errorf("in-place upgrade requires an installed OneKVM system")
	}
	cmdline := ReadTrim(filepath.Join(root, "proc/cmdline"))
	slot := CmdlineValue(cmdline, "rauc.slot")
	if slot != "A" && slot != "B" {
		return SlotState{}, fmt.Errorf("cannot determine active A/B slot from kernel command line")
	}
	rootDev := RootDevice(root)
	slotA, slotB := d.Disk+"p2", d.Disk+"p3"
	var state SlotState
	switch slot {
	case "A":
		if rootDev != slotA {
			return SlotState{}, fmt.Errorf("active root device %q disagrees with boot slot A", rootDev)
		}
		state = SlotState{CurrentSlot: "A", TargetSlot: "B", CurrentDevice: slotA, TargetDevice: slotB}
	case "B":
		if rootDev != slotB {
			return SlotState{}, fmt.Errorf("active root device %q disagrees with boot slot B", rootDev)
		}
		state = SlotState{CurrentSlot: "B", TargetSlot: "A", CurrentDevice: slotB, TargetDevice: slotA}
	}
	targetPart := filepath.Base(state.TargetDevice)
	sectors, err := ReadNumber(filepath.Join(root, "sys/class/block", targetPart, "size"))
	if err != nil || sectors < MinRootSlotSectors {
		return SlotState{}, fmt.Errorf("inactive slot %s is missing or smaller than 128 MiB", state.TargetDevice)
	}
	state.TargetSectors = sectors

	// A mapped slot can be busy without its physical path appearing in
	// /proc/mounts. Reject it before changing the boot environment.
	holders, err := os.ReadDir(filepath.Join(root, "sys/class/block", targetPart, "holders"))
	if err != nil && !os.IsNotExist(err) {
		return SlotState{}, fmt.Errorf("check inactive slot holders: %w", err)
	}
	if len(holders) != 0 {
		return SlotState{}, fmt.Errorf("inactive slot %s is in use by %s", state.TargetDevice, holders[0].Name())
	}
	mounts, err := Mounts(root)
	if err != nil {
		return SlotState{}, err
	}
	for _, m := range mounts {
		dev := m.Device
		if resolved, e := filepath.EvalSymlinks(dev); e == nil {
			dev = resolved
		}
		if dev == state.TargetDevice {
			return SlotState{}, fmt.Errorf("inactive slot %s is currently mounted at %s", state.TargetDevice, m.Path)
		}
	}

	state.CurrentVersion = InstalledVersion(root)
	state.CurrentBuild = ReadTrim(filepath.Join(root, "usr/share/onekvm/build-id"))
	if state.CurrentBuild == "" {
		state.CurrentBuild = CmdlineValue(cmdline, "onekvm.build-id")
	}
	return state, nil
}

// InstalledVersion returns VERSION_ID from /etc/os-release (or /usr/lib/os-release).
func InstalledVersion(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "etc/os-release"))
	if os.IsNotExist(err) {
		data, err = os.ReadFile(filepath.Join(root, "usr/lib/os-release"))
	}
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "VERSION_ID="); ok {
			return strings.Trim(value, "\"'")
		}
	}
	return ""
}

// CheckUpgradeVersion verifies that the target image is the same or a newer
// system version than the currently installed system.
func CheckUpgradeVersion(source string, image Image) error {
	return checkConfigVersion(source, image)
}

// Upgrade performs an in-place A/B upgrade from a local image or release asset.
func Upgrade(ctx context.Context, d Device, source string, asset *ReleaseAsset, policy *NetworkPolicy, report Reporter) (UpgradeResult, error) {
	return upgrade(ctx, "/", d, source, asset, nil, policy, report)
}

// UpgradeDownloaded performs an in-place A/B upgrade from an already-verified
// DownloadedImage.
func UpgradeDownloaded(ctx context.Context, d Device, image *DownloadedImage, policy *NetworkPolicy, report Reporter) (UpgradeResult, error) {
	if image == nil || !SameDisk(d, image.device) || image.Image.Profile != d.Profile {
		return UpgradeResult{}, fmt.Errorf("download does not match the selected target")
	}
	return upgrade(ctx, "/", d, image.Source, nil, image, policy, report)
}

func upgrade(ctx context.Context, root string, d Device, source string, asset *ReleaseAsset, downloaded *DownloadedImage, policy *NetworkPolicy, report Reporter) (res UpgradeResult, err error) {
	if report == nil {
		report = Report
	}
	if !d.Reinstall {
		return res, fmt.Errorf("in-place upgrade requires an installed OneKVM system")
	}
	if err := policy.Validate(); err != nil {
		return res, err
	}
	if err := d.CanArm(); err != nil {
		return res, err
	}
	for _, name := range []string{MarkerName, "onekvm-install.started.json"} {
		if _, e := os.Lstat(filepath.Join(d.BootMount, name)); e == nil {
			return res, ErrActiveInstallation
		} else if !os.IsNotExist(e) {
			return res, e
		}
	}
	current, err := ProbeTarget(root, d, d.Profile)
	if err != nil {
		return res, err
	}
	if !SameDisk(d, current) {
		return res, fmt.Errorf("storage changed since detection")
	}
	machine, err := MachineFor(d.Profile)
	if err != nil {
		return res, err
	}
	upgrader, ok := machine.(SlotUpgrader)
	if !ok {
		return res, fmt.Errorf("in-place upgrade is unavailable for %s", d.Profile)
	}

	var slots SlotState
	var imageFile *os.File
	var info Image
	var cleanupDownload *DownloadedImage

	releaseLease, err := AcquireUserdataWriteLease(root)
	if err != nil {
		return res, err
	}
	defer func() {
		if imageFile != nil {
			_ = imageFile.Close()
		}
		if cleanupDownload != nil {
			_ = cleanupDownload.Close()
		}
		if rErr := releaseLease(); err == nil && rErr != nil {
			err = rErr
		}
	}()

	err = report("op.upgrade_check", func(p Progress) error {
		var e error
		slots, e = upgrader.ProbeSlots(root, d)
		if e != nil {
			return e
		}
		if downloaded != nil {
			downloaded.mu.Lock()
			closed := downloaded.closed
			info = downloaded.Image
			path := downloaded.Source
			same := SameDisk(d, downloaded.device)
			downloaded.mu.Unlock()
			if closed || !same || info.Profile != d.Profile || info.PublisherFileSHA256 == "" {
				return fmt.Errorf("download does not match the selected target and trusted image")
			}
			imageFile, e = os.Open(path)
			if e != nil {
				return e
			}
		} else {
			cleanupDownload = &DownloadedImage{}
			if asset != nil {
				e = DownloadImage(ctx, d, *asset, cleanupDownload, func(_ string, op func(Progress) error) error { return op(p) })
			} else {
				input, openErr := openPublisherInput(source)
				if openErr != nil {
					return openErr
				}
				defer input.Close()
				e = cleanupDownload.receive(ctx, d, input, d.Profile, -1, "", p)
			}
			if e != nil {
				return e
			}
			info = cleanupDownload.Image
			imageFile, e = os.Open(cleanupDownload.Source)
			if e != nil {
				return e
			}
		}
		if info.Profile != d.Profile || info.PublisherFileSHA256 == "" {
			return fmt.Errorf("a trusted image for the selected target is required")
		}
		if err := CheckUpgradeVersion(slots.CurrentVersion, info); err != nil {
			return err
		}
		if err := CheckNetworkPolicy(info, policy); err != nil {
			return err
		}
		rounded := (info.RootBytes + 511) / 512 * 512
		if info.RootBytes < 4096 || rounded > slots.TargetSectors*512 || info.RootStart <= 0 || info.RootStart*512+rounded > info.PayloadSize {
			return fmt.Errorf("image root filesystem does not fit inactive slot %s", slots.TargetDevice)
		}
		return nil
	})
	if err != nil {
		return res, err
	}

	var permReport PermissionFixReport
	err = report("op.upgrade_perms", func(Progress) error {
		var e error
		permReport, e = FixUpgradePermissions(root)
		if e != nil {
			return e
		}
		if policy != nil {
			if e := writeUpgradeNetworkPolicy(root, info, policy); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}

	if err := upgrader.UpgradeSlot(ctx, root, d, slots, imageFile, info, report); err != nil {
		return res, err
	}

	var access AccessInfo
	if snap, snapErr := SnapshotSystem(root); snapErr == nil {
		access = snap.Access
		clear(snap.Data)
	}

	res = UpgradeResult{
		FromSlot:     slots.CurrentSlot,
		ToSlot:       slots.TargetSlot,
		TargetDevice: slots.TargetDevice,
		BuildID:      info.BuildID,
		Permissions:  permReport,
		Access:       access,
	}
	return res, nil
}

func writeUpgradeNetworkPolicy(root string, info Image, policy *NetworkPolicy) error {
	if err := CheckNetworkPolicy(info, policy); err != nil {
		return err
	}
	dir := filepath.Join(root, "etc/onekvm")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	path := filepath.Join(dir, "network-policy.json")
	if len(policy.Disabled) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := WritePrivate(path, data); err != nil {
		return err
	}
	return os.Chmod(path, 0644)
}

// WriteRootSlot writes the verified image's root filesystem into the inactive
// A/B slot device and verifies SHA-256 readback of the entire written range.
func WriteRootSlot(targetPath string, imageFile *os.File, info Image, targetSectors int64, progress Progress) (string, error) {
	rounded := (info.RootBytes + 511) / 512 * 512
	if info.RootBytes < 4096 || rounded <= 0 || rounded > targetSectors*512 {
		return "", fmt.Errorf("root filesystem size (%d bytes) exceeds target slot (%d bytes)", info.RootBytes, targetSectors*512)
	}
	if info.RootStart <= 0 || info.RootStart*512+rounded > info.PayloadSize {
		return "", fmt.Errorf("root filesystem range exceeds verified image payload")
	}
	target, err := os.OpenFile(targetPath, os.O_RDWR|syscall.O_EXCL, 0)
	if err != nil {
		return "", fmt.Errorf("open inactive slot %s: %w", targetPath, err)
	}
	defer target.Close()
	if err := syscall.Flock(int(target.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", fmt.Errorf("lock inactive slot %s: %w", targetPath, err)
	}
	if _, err := target.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	totalProgress := rounded * 2 // write + readback
	writeProgress := func(done, _ int64) {
		if progress != nil {
			progress(done, totalProgress)
		}
	}
	readProgress := func(done, _ int64) {
		if progress != nil {
			progress(rounded+done, totalProgress)
		}
	}
	src := io.NewSectionReader(imageFile, info.RootStart*512, rounded)
	writeHash := sha256.New()
	n, err := CopyProgress(io.MultiWriter(target, writeHash), src, rounded, writeProgress)
	if err != nil {
		return "", fmt.Errorf("write rootfs to %s: %w", targetPath, err)
	}
	if n != rounded {
		return "", fmt.Errorf("short write to %s: wrote %d of %d bytes", targetPath, n, rounded)
	}
	if err := target.Sync(); err != nil {
		return "", fmt.Errorf("sync %s: %w", targetPath, err)
	}
	if _, err := target.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	readHash := sha256.New()
	n, err = CopyProgress(readHash, io.LimitReader(target, rounded), rounded, readProgress)
	if err != nil {
		return "", fmt.Errorf("verify readback of %s: %w", targetPath, err)
	}
	want := hex.EncodeToString(writeHash.Sum(nil))
	got := hex.EncodeToString(readHash.Sum(nil))
	if n != rounded || got != want {
		return "", fmt.Errorf("inactive slot readback SHA-256 mismatch on %s", targetPath)
	}
	return want, nil
}

// WriteBootFile writes a verified boot file into the mounted boot FAT.
// Legacy 32 MiB NanoKVM boot partitions use in-place cluster reuse so tight
// free space does not fail with ENOSPC; 128 MiB partitions use atomic rename.
func WriteBootFile(path string, data []byte, inPlace bool) error {
	if len(data) == 0 {
		return fmt.Errorf("empty boot file %s", filepath.Base(path))
	}
	if inPlace {
		return RewriteBootPayload(path, data)
	}
	tmp := path + ".new"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	want := sha256.Sum256(data)
	got, err := HashFile(tmp, nil)
	if err != nil {
		return err
	}
	if got != hex.EncodeToString(want[:]) {
		return fmt.Errorf("boot file readback mismatch: %s", filepath.Base(path))
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// WriteImageRefreshPending records the upgraded build ID so initramfs retires
// stale /usr and /etc overlay copies on the next boot.
func WriteImageRefreshPending(root, buildID string) error {
	if root == "" {
		root = "/"
	}
	dir := filepath.Join(root, "mnt/storage/onekvm")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return WritePrivate(filepath.Join(dir, ".image-refresh-pending"), []byte(strings.TrimSpace(buildID)+"\n"))
}

// ValidBuildID checks that a build ID contains only safe printable tokens.
func ValidBuildID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 96 {
		return false
	}
	for _, r := range s {
		if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
