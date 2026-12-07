package nanokvm

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

const nanokvmLegacyBootSectors = int64(65536) // 32 MiB FAT on 0.1.0

func (m Machine) ProbeSlots(root string, d installer.Device) (installer.SlotState, error) {
	if d.Profile != m.Profile() || !d.Reinstall {
		return installer.SlotState{}, fmt.Errorf("in-place upgrade requires an installed NanoKVM system")
	}
	if d.BootMount == "" || (d.BootSectors != nanokvmLegacyBootSectors && d.BootSectors != 262144) {
		return installer.SlotState{}, fmt.Errorf("unsupported NanoKVM boot partition size (%d sectors)", d.BootSectors)
	}
	envPath := filepath.Join(d.BootMount, "uEnv.txt")
	envData, err := os.ReadFile(envPath)
	if err != nil {
		return installer.SlotState{}, fmt.Errorf("read boot environment %s: %w", envPath, err)
	}
	if _, err := parseNanokvmEnv(envData); err != nil {
		return installer.SlotState{}, err
	}
	return installer.ProbeABSlots(root, d)
}

type nanokvmEnv struct {
	bootSlot    string
	stateA      string
	stateB      string
	othbootargs string
	sdboot      string
}

func parseNanokvmEnv(raw []byte) (nanokvmEnv, error) {
	clean := strings.ReplaceAll(string(raw), "\x00", "")
	var env nanokvmEnv
	for _, line := range strings.Split(clean, "\n") {
		line = strings.TrimRight(line, "\r")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "boot_slot":
			env.bootSlot = val
		case "rauc_state_A":
			env.stateA = val
		case "rauc_state_B":
			env.stateB = val
		case "othbootargs":
			env.othbootargs = val
		case "sdboot":
			env.sdboot = val
		}
	}
	if env.othbootargs == "" || env.sdboot == "" {
		return env, fmt.Errorf("uEnv.txt is missing required othbootargs or sdboot entries")
	}
	if env.bootSlot != "A" && env.bootSlot != "B" {
		return env, fmt.Errorf("uEnv.txt has invalid boot_slot %q", env.bootSlot)
	}
	if env.stateA != "good" && env.stateA != "bad" {
		env.stateA = "good"
	}
	if env.stateB != "good" && env.stateB != "bad" {
		env.stateB = "good"
	}
	return env, nil
}

// migrateNanokvmBootargs mirrors onekvm-nanokvm-bootchooser's current_bootargs:
// when both legacy loglevel=7 and systemd.show_status=yes are present, switch
// to quieter boot defaults while keeping all device-specific arguments intact.
func migrateNanokvmBootargs(original string) string {
	fields := strings.Fields(original)
	oldLevel, oldStatus, hasConsoleTTY := false, false, false
	for _, arg := range fields {
		switch {
		case arg == "loglevel=7":
			oldLevel = true
		case arg == "systemd.show_status=yes":
			oldStatus = true
		case strings.HasPrefix(arg, "systemd.tty.") && strings.Contains(arg, ".console="):
			hasConsoleTTY = true
		}
	}
	if !oldLevel || !oldStatus {
		return original
	}
	var out []string
	for _, arg := range fields {
		switch arg {
		case "loglevel=7":
			out = append(out, "loglevel=4")
		case "systemd.show_status=yes":
			out = append(out, "systemd.show_status=auto")
			if !hasConsoleTTY {
				out = append(out, "systemd.tty.term.console=vt220", "systemd.tty.rows.console=24", "systemd.tty.columns.console=80")
			}
		default:
			out = append(out, arg)
		}
	}
	return strings.Join(out, " ")
}

func formatNanokvmEnv(env nanokvmEnv, selected, rootDevice, rootFSType, buildID string) ([]byte, error) {
	if selected != "A" && selected != "B" {
		return nil, fmt.Errorf("invalid NanoKVM slot %q", selected)
	}
	if !installer.ValidBuildID(buildID) {
		return nil, fmt.Errorf("invalid NanoKVM build ID %q", buildID)
	}
	if rootFSType == "" {
		rootFSType = "squashfs"
	}
	bootfile := "boot.sd"
	if selected == "B" {
		bootfile = "boot-b.itb"
	}
	oth := migrateNanokvmBootargs(env.othbootargs)
	var b bytes.Buffer
	fmt.Fprintf(&b, "boot_slot=%s\n", selected)
	fmt.Fprintf(&b, "bootfile=%s\n", bootfile)
	fmt.Fprintf(&b, "root=root=%s rootfstype=%s ro rootwait rauc.slot=%s onekvm.build-id=%s\n",
		rootDevice, rootFSType, selected, buildID)
	fmt.Fprintf(&b, "rauc_state_A=%s\n", env.stateA)
	fmt.Fprintf(&b, "rauc_state_B=%s\n", env.stateB)
	fmt.Fprintf(&b, "othbootargs=%s\n", oth)
	fmt.Fprintf(&b, "sdboot=%s\n", env.sdboot)
	b.WriteByte(0)
	return b.Bytes(), nil
}

func (m Machine) UpgradeSlot(ctx context.Context, root string, d installer.Device, slots installer.SlotState, imageFile *os.File, info installer.Image, report installer.Reporter) error {
	if info.Profile != m.Profile() {
		return fmt.Errorf("wrong image profile %q for NanoKVM upgrade", info.Profile)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Read and validate all boot payloads from the verified image before touching disk.
	fat := io.NewSectionReader(imageFile, info.BootStart*512, info.BootSectors*512)
	lower := strings.ToLower(slots.TargetSlot)
	fitData, buildID, recoveryZip, err := extractNanokvmUpgradeBoot(fat, slots.TargetSlot, info.BuildID)
	if err != nil {
		return err
	}

	inPlace := d.BootSectors <= nanokvmLegacyBootSectors
	targetBootFile := "boot.sd"
	if slots.TargetSlot == "B" {
		targetBootFile = "boot-b.itb"
	}
	if err := checkNanokvmBootSpace(d.BootMount, targetBootFile, int64(len(fitData)), int64(len(recoveryZip)), inPlace); err != nil {
		return err
	}

	envPath := filepath.Join(d.BootMount, "uEnv.txt")
	rawEnv, err := os.ReadFile(envPath)
	if err != nil {
		return fmt.Errorf("read uEnv.txt: %w", err)
	}
	env, err := parseNanokvmEnv(rawEnv)
	if err != nil {
		return err
	}

	// Preserve active slot's current build ID and rootfstype when marking target bad.
	activeBuildFile := filepath.Join(d.BootMount, "build-id-"+strings.ToLower(slots.CurrentSlot))
	activeBuild := installer.ReadTrim(activeBuildFile)
	if !installer.ValidBuildID(activeBuild) {
		activeBuild = slots.CurrentBuild
	}
	if !installer.ValidBuildID(activeBuild) {
		activeBuild = buildID
	}
	activeFSType := currentRootFSType(root)

	// Step 1: mark target (inactive) slot bad before writing rootfs.
	err = report("op.upgrade_mark", func(installer.Progress) error {
		marked := env
		if slots.TargetSlot == "A" {
			marked.stateA = "bad"
		} else {
			marked.stateB = "bad"
		}
		payload, e := formatNanokvmEnv(marked, slots.CurrentSlot, slots.CurrentDevice, activeFSType, activeBuild)
		if e != nil {
			return e
		}
		return installer.WriteBootFile(envPath, payload, false)
	})
	if err != nil {
		return err
	}

	// Step 2: write inactive rootfs slot and verify SHA-256 readback.
	err = report("op.upgrade_rootfs", func(p installer.Progress) error {
		_, e := installer.WriteRootSlot(slots.TargetDevice, imageFile, info, slots.TargetSectors, p)
		return e
	})
	if err != nil {
		return err
	}

	// Step 3: write inactive slot's FIT, build-id, recovery.zip, and refresh marker.
	err = report("op.upgrade_boot", func(installer.Progress) error {
		if e := installer.WriteBootFile(filepath.Join(d.BootMount, targetBootFile), fitData, inPlace); e != nil {
			return fmt.Errorf("write %s: %w", targetBootFile, e)
		}
		if e := installer.WriteBootFile(filepath.Join(d.BootMount, "build-id-"+lower), []byte(buildID+"\n"), false); e != nil {
			return fmt.Errorf("write build-id-%s: %w", lower, e)
		}
		if len(recoveryZip) > 0 {
			if e := installer.WriteBootFile(filepath.Join(d.BootMount, "recovery.zip"), recoveryZip, inPlace); e != nil {
				return fmt.Errorf("write recovery.zip: %w", e)
			}
		}
		if e := installer.WriteImageRefreshPending(root, buildID); e != nil {
			return fmt.Errorf("write image refresh marker: %w", e)
		}
		if e := os.Remove(filepath.Join(d.BootMount, "boot_retry_time.txt")); e != nil && !os.IsNotExist(e) {
			return e
		}
		return installer.SyncDir(d.BootMount)
	})
	if err != nil {
		return err
	}

	// Step 4: mark target slot good and switch uEnv.txt to boot target slot next.
	return report("op.upgrade_switch", func(installer.Progress) error {
		next := env
		if slots.TargetSlot == "A" {
			next.stateA = "good"
		} else {
			next.stateB = "good"
		}
		payload, e := formatNanokvmEnv(next, slots.TargetSlot, slots.TargetDevice, info.RootFSType, buildID)
		if e != nil {
			return e
		}
		return installer.WriteBootFile(envPath, payload, false)
	})
}

func extractNanokvmUpgradeBoot(fat io.ReaderAt, targetSlot, fallbackBuild string) (fit []byte, buildID string, recoveryZip []byte, err error) {
	lower := strings.ToLower(targetSlot)
	if targetSlot == "A" {
		fit, err = installer.FatFile(fat, "boot.sd", 16*installer.MiB)
		if err != nil {
			return nil, "", nil, fmt.Errorf("extract boot.sd: %w", err)
		}
	} else {
		fit, err = installer.FatFile(fat, "boot-b.itb", 16*installer.MiB)
		if err != nil {
			// Compact release carriers store one FIT (boot.sd) and declare
			// bootclone=A with matching build-id-a and build-id-b.
			clone, cloneErr := installer.FatFile(fat, "bootclone", 64)
			idA, errA := installer.FatFile(fat, "build-id-a", 128)
			idB, errB := installer.FatFile(fat, "build-id-b", 128)
			if cloneErr != nil || errA != nil || errB != nil || strings.TrimSpace(string(clone)) != "A" ||
				strings.TrimSpace(string(idA)) != strings.TrimSpace(string(idB)) {
				return nil, "", nil, fmt.Errorf("extract boot-b.itb: %w", err)
			}
			fit, err = installer.FatFile(fat, "boot.sd", 16*installer.MiB)
			if err != nil {
				return nil, "", nil, fmt.Errorf("extract boot.sd for slot B: %w", err)
			}
		}
	}
	if len(fit) < 40 || binary.BigEndian.Uint32(fit[:4]) != 0xd00dfeed || len(fit) >= 16*installer.MiB {
		return nil, "", nil, fmt.Errorf("invalid NanoKVM FIT boot payload")
	}
	if rawID, idErr := installer.FatFile(fat, "build-id-"+lower, 128); idErr == nil {
		buildID = strings.TrimSpace(string(rawID))
	} else {
		buildID = strings.TrimSpace(fallbackBuild)
	}
	if !installer.ValidBuildID(buildID) {
		return nil, "", nil, fmt.Errorf("invalid build ID in image boot partition")
	}
	if rz, rzErr := installer.FatFile(fat, "recovery.zip", 32*installer.MiB); rzErr == nil {
		recoveryZip = rz
	}
	return fit, buildID, recoveryZip, nil
}

func checkNanokvmBootSpace(bootMount, targetBootFile string, fitSize, recoverySize int64, inPlace bool) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(bootMount, &st); err != nil {
		return err
	}
	avail := int64(st.Bavail) * int64(st.Bsize)
	if inPlace {
		// Reusing the existing target file's clusters frees its current size.
		var existingFIT, existingRecovery int64
		if info, err := os.Stat(filepath.Join(bootMount, targetBootFile)); err == nil {
			existingFIT = info.Size()
		}
		if recoverySize > 0 {
			if info, err := os.Stat(filepath.Join(bootMount, "recovery.zip")); err == nil {
				existingRecovery = info.Size()
			}
		}
		deltaFIT := max(int64(0), fitSize-existingFIT)
		deltaRec := max(int64(0), recoverySize-existingRecovery)
		if avail < deltaFIT+deltaRec+256*1024 {
			return fmt.Errorf("boot partition has insufficient free space for upgrade (%d KiB available)", avail/1024)
		}
		return nil
	}
	needed := max(fitSize, recoverySize) + installer.MiB
	if avail < needed {
		return fmt.Errorf("boot partition has insufficient free space for upgrade (%d MiB needed, %d MiB available)", needed/installer.MiB, avail/installer.MiB)
	}
	return nil
}

func currentRootFSType(root string) string {
	mounts, err := installer.Mounts(root)
	if err != nil {
		return "squashfs"
	}
	for _, m := range mounts {
		if (m.Path == "/mnt/.rofs" || m.Path == "/rofs") && (m.Type == "squashfs" || m.Type == "erofs") {
			return m.Type
		}
	}
	return "squashfs"
}
