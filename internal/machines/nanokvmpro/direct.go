package nanokvmpro

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

func (m Machine) InstallDirect(ctx context.Context, d installer.Device, source string, asset *installer.ReleaseAsset, downloaded *installer.DownloadedImage, firstboot []byte, report installer.Reporter) (installer.AccessInfo, error) {
	var access installer.AccessInfo
	if d.Reinstall {
		return access, fmt.Errorf("reinstallation requires recovery")
	}
	if m.media != "sd" {
		return access, fmt.Errorf("eMMC installation requires recovery")
	}
	var local installer.Image
	var localFile *os.File
	defer func() {
		if localFile != nil {
			localFile.Close()
		}
	}()
	err := report("op.direct_check", func(p installer.Progress) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := m.Probe("/")
		if err != nil {
			return err
		}
		if !installer.SameDisk(d, current) {
			return fmt.Errorf("Pro target changed")
		}
		if err = m.CheckDisk(d); err != nil {
			return err
		}
		if _, err = installer.AccessFromFirstboot(firstboot); err != nil {
			return err
		}
		policy, err := installer.ParseNetworkPolicy(firstboot)
		if err != nil {
			return err
		}
		localFile, local, err = installer.OpenVerifiedDirect(ctx, d, source, asset, downloaded, p)
		if err != nil {
			return err
		}
		if err := installer.CheckNetworkPolicy(local, policy); err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		return access, err
	}
	// The first potentially destructive step is reported before unmounting.
	err = report("op.direct_write", func(p installer.Progress) error {
		if err := m.CheckDisk(d); err != nil {
			return err
		}
		if err := detachSD(d.Disk); err != nil {
			return err
		}
		target, err := os.OpenFile(d.Disk, os.O_RDWR|syscall.O_EXCL, 0)
		if err != nil {
			return err
		}
		defer target.Close()
		stat, err := target.Stat()
		if err != nil {
			return err
		}
		if stat.Mode()&os.ModeDevice == 0 || stat.Mode()&os.ModeCharDevice != 0 {
			return fmt.Errorf("target is not a whole block device")
		}
		if err = syscall.Flock(int(target.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
		if _, err = localFile.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return m.WritePayload(target, localFile, local, p)
	})
	if err != nil {
		return access, err
	}
	err = report("op.direct_config", func(installer.Progress) error {
		if _, err := installer.Run("blockdev", "--rereadpt", d.Disk); err != nil {
			return err
		}
		part := d.Disk + "p1"
		sys := "/sys/class/block/" + filepath.Base(part)
		found := false
		for i := 0; i < 100; i++ {
			start, e := installer.ReadNumber(sys + "/start")
			sectors, e2 := installer.ReadNumber(sys + "/size")
			if e == nil && e2 == nil && start == local.BootStart && sectors == local.BootSectors {
				found = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !found {
			return fmt.Errorf("new SD boot partition did not appear")
		}
		mount, err := os.MkdirTemp("/run", "onekvm-sd-boot-")
		if err != nil {
			return err
		}
		defer os.Remove(mount)
		if err = syscall.Mount(part, mount, "vfat", syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, "fmask=0177,dmask=0077"); err != nil {
			return err
		}
		mounted := true
		defer func() {
			if mounted {
				_ = syscall.Unmount(mount, 0)
			}
		}()
		if err = installer.WritePrivate(filepath.Join(mount, "firstboot.txt"), firstboot); err != nil {
			return err
		}
		if err = validateProSDCard(mount); err != nil {
			return err
		}
		if err = syscall.Unmount(mount, 0); err != nil {
			return err
		}
		mounted = false
		return nil
	})
	if err != nil {
		return access, err
	}
	// SD-first selection belongs to the primary SPL. Writing an SD image must
	// not replace the factory eMMC U-Boot policy or its kernel arguments.
	return installer.AccessFromFirstboot(firstboot)
}

func detachSD(disk string) error {
	mounts, err := installer.Mounts("/")
	if err != nil {
		return err
	}
	sort.Slice(mounts, func(i, j int) bool { return len(mounts[i].Path) > len(mounts[j].Path) })
	for _, m := range mounts {
		device, _ := filepath.EvalSymlinks(m.Device)
		if device == "" {
			device = m.Device
		}
		if device != disk && installer.ParentDisk(device) != disk {
			continue
		}
		switch m.Path {
		case "/", "/boot", "/usr", "/var", "/home":
			return fmt.Errorf("SD contains an active system mount: %s", m.Path)
		}
		if strings.HasPrefix(m.Path, "/proc/") || strings.HasPrefix(m.Path, "/sys/") {
			return fmt.Errorf("unsafe SD mountpoint")
		}
		if err = syscall.Unmount(m.Path, 0); err != nil {
			return fmt.Errorf("unmount SD %s: %w", m.Path, err)
		}
	}
	return installer.TargetIdle(disk)
}

func validateProSDCard(boot string) error {
	for _, name := range []string{"boot.scr", "boot-a.scr", "boot-b.scr", "Image-a", "ax630c-a.dtb", "initramfs-a.uimg", "bootgrow"} {
		st, err := os.Stat(filepath.Join(boot, name))
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || st.Size() == 0 {
			return fmt.Errorf("missing Pro SD boot file: %s", name)
		}
	}
	if installer.ReadTrim(filepath.Join(boot, "bootgrow")) != "128" {
		return fmt.Errorf("image lacks the 128 MiB installed boot layout marker")
	}
	return nil
}
