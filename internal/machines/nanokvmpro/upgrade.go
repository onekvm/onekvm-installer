package nanokvmpro

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

func (m Machine) ProbeSlots(root string, d installer.Device) (installer.SlotState, error) {
	if err := m.validateInstalled(d); err != nil {
		return installer.SlotState{}, err
	}
	if d.BootMount == "" {
		return installer.SlotState{}, fmt.Errorf("Pro boot partition is not mounted")
	}
	return installer.ProbeABSlots(root, d)
}

type proUpgradeBoot struct {
	kernel      []byte
	dtb         []byte
	initramfs   []byte
	bootScript  []byte
	buildID     string
	recoveryZip []byte
}

func extractProUpgradeBoot(fat io.ReaderAt, profile, targetSlot, fallbackBuild string) (proUpgradeBoot, error) {
	var b proUpgradeBoot
	if format, err := installer.FatFile(fat, "image-format", 64); err == nil {
		if strings.TrimSpace(string(format)) != profile {
			return b, fmt.Errorf("image format %q does not match target %s", strings.TrimSpace(string(format)), profile)
		}
	}
	lower := strings.ToLower(targetSlot)
	var err error
	if b.kernel, err = installer.FatFile(fat, "Image-a", 32*installer.MiB); err != nil {
		return b, fmt.Errorf("extract Image-a: %w", err)
	}
	if err := validateBootstrapPayload("Image", b.kernel); err != nil {
		return b, err
	}
	if b.dtb, err = installer.FatFile(fat, "ax630c-a.dtb", 8*installer.MiB); err != nil {
		return b, fmt.Errorf("extract ax630c-a.dtb: %w", err)
	}
	if err := validateBootstrapPayload("board.dtb", b.dtb); err != nil {
		return b, err
	}
	if b.initramfs, err = installer.FatFile(fat, "initramfs-a.uimg", 32*installer.MiB); err != nil {
		return b, fmt.Errorf("extract initramfs-a.uimg: %w", err)
	}
	if err := validateBootstrapPayload("initramfs.uimg", b.initramfs); err != nil {
		return b, err
	}
	if b.bootScript, err = installer.FatFile(fat, "boot-"+lower+".scr", 65536); err != nil {
		return b, fmt.Errorf("extract boot-%s.scr: %w", lower, err)
	}
	if err := validateProScript(b.bootScript); err != nil {
		return b, err
	}
	if rawID, idErr := installer.FatFile(fat, "build-id-"+lower, 128); idErr == nil {
		b.buildID = strings.TrimSpace(string(rawID))
	} else {
		b.buildID = strings.TrimSpace(fallbackBuild)
	}
	if !installer.ValidBuildID(b.buildID) {
		return b, fmt.Errorf("invalid build ID in Pro image boot partition")
	}
	if rz, rzErr := installer.FatFile(fat, "recovery.zip", 32*installer.MiB); rzErr == nil {
		b.recoveryZip = rz
	}
	return b, nil
}

func validateProScript(raw []byte) error {
	if len(raw) < 72 || binary.BigEndian.Uint32(raw) != 0x27051956 ||
		int(binary.BigEndian.Uint32(raw[12:])) != len(raw)-64 || raw[29] != 22 || raw[30] != 6 || raw[31] != 0 ||
		int(binary.BigEndian.Uint32(raw[64:])) != len(raw)-72 || binary.BigEndian.Uint32(raw[68:]) != 0 {
		return fmt.Errorf("invalid Pro boot script")
	}
	header := bytes.Clone(raw[:64])
	clear(header[4:8])
	if crc32.ChecksumIEEE(header) != binary.BigEndian.Uint32(raw[4:]) ||
		crc32.ChecksumIEEE(raw[64:]) != binary.BigEndian.Uint32(raw[24:]) {
		return fmt.Errorf("Pro boot script CRC mismatch")
	}
	return nil
}

func (m Machine) UpgradeSlot(ctx context.Context, root string, d installer.Device, slots installer.SlotState, imageFile *os.File, info installer.Image, report installer.Reporter) error {
	if info.Profile != m.Profile() {
		return fmt.Errorf("wrong image profile %q for %s upgrade", info.Profile, m.Profile())
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fat := io.NewSectionReader(imageFile, info.BootStart*512, info.BootSectors*512)
	boot, err := extractProUpgradeBoot(fat, m.Profile(), slots.TargetSlot, info.BuildID)
	if err != nil {
		return err
	}
	lower := strings.ToLower(slots.TargetSlot)
	legacyRawEMMC := m.media == "emmc" && d.BootStart == proBootStart && strings.Contains(string(boot.bootScript[72:]), "mmc read ")

	// Step 1: mark inactive target slot bad before writing rootfs.
	err = report("op.upgrade_mark", func(installer.Progress) error {
		return installer.WriteBootFile(filepath.Join(d.BootMount, "state-"+slots.TargetSlot), []byte("bad\n"), false)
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

	// Step 3: write inactive slot's kernel, DTB, initramfs, boot script, build-id, recovery.zip.
	err = report("op.upgrade_boot", func(p installer.Progress) error {
		files := []struct {
			name string
			data []byte
		}{
			{"Image-" + lower, boot.kernel},
			{"ax630c-" + lower + ".dtb", boot.dtb},
			{"initramfs-" + lower + ".uimg", boot.initramfs},
			{"boot-" + lower + ".scr", boot.bootScript},
			{"build-id-" + lower, []byte(boot.buildID + "\n")},
		}
		if len(boot.recoveryZip) > 0 {
			files = append(files, struct {
				name string
				data []byte
			}{"recovery.zip", boot.recoveryZip})
		}
		for _, f := range files {
			if e := installer.WriteBootFile(filepath.Join(d.BootMount, f.name), f.data, false); e != nil {
				return fmt.Errorf("write %s: %w", f.name, e)
			}
		}
		if legacyRawEMMC {
			if e := writeLegacyProEMMCSlot(d.Disk, d.BootMount, slots.TargetSlot, boot, p); e != nil {
				return e
			}
		}
		// Preserve legacy isolated Pro upper when upgrading to shared upper.
		cmdline := installer.ReadTrim(filepath.Join(root, "proc/cmdline"))
		if isolated := installer.CmdlineValue(cmdline, "overlayrootisolated"); isolated == "A" || isolated == "B" {
			legacyPath := filepath.Join(root, "mnt/storage/.legacy-active-slot")
			if e := installer.WritePrivate(legacyPath, []byte(slots.CurrentSlot+"\n")); e != nil {
				return e
			}
		}
		if e := installer.WriteImageRefreshPending(root, boot.buildID); e != nil {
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

	// Step 4: mark target slot good and switch boot.scr (+ legacy raw selector if applicable).
	return report("op.upgrade_switch", func(p installer.Progress) error {
		if e := installer.WriteBootFile(filepath.Join(d.BootMount, "state-"+slots.TargetSlot), []byte("good\n"), false); e != nil {
			return fmt.Errorf("mark slot %s good: %w", slots.TargetSlot, e)
		}
		bootScrPath := filepath.Join(d.BootMount, "boot.scr")
		if e := installer.WriteBootFile(bootScrPath, boot.bootScript, false); e != nil {
			return fmt.Errorf("activate boot.scr: %w", e)
		}
		if legacyRawEMMC {
			f, e := os.OpenFile(d.Disk, os.O_RDWR, 0)
			if e != nil {
				return e
			}
			defer f.Close()
			if e := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
				return e
			}
			sum := sha256.Sum256(boot.bootScript)
			if e := writeProRawFile(f, bootScrPath, proSelector, 65536, hex.EncodeToString(sum[:]), p); e != nil {
				return e
			}
		}
		return nil
	})
}

func writeLegacyProEMMCSlot(disk, bootMount, targetSlot string, boot proUpgradeBoot, p installer.Progress) error {
	base := proPrefix
	if targetSlot == "B" {
		base = proBackupKernel
	}
	lower := strings.ToLower(targetSlot)
	f, err := os.OpenFile(disk, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	entries := []struct {
		name          string
		data          []byte
		offset, limit int64
	}{
		{"Image-" + lower, boot.kernel, base, 32 * installer.MiB},
		{"ax630c-" + lower + ".dtb", boot.dtb, base + 32*installer.MiB, 8 * installer.MiB},
		{"initramfs-" + lower + ".uimg", boot.initramfs, base + 40*installer.MiB, proSelector - (proBackupKernel + 40*installer.MiB)},
	}
	for _, entry := range entries {
		sum := sha256.Sum256(entry.data)
		if err := writeProRawFile(f, filepath.Join(bootMount, entry.name), entry.offset, entry.limit, hex.EncodeToString(sum[:]), p); err != nil {
			return err
		}
	}
	return nil
}
