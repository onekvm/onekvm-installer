package nanokvm

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

// buildTestFAT16 creates a minimal valid 16 MiB FAT16 filesystem containing files.
func buildTestFAT16(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	const (
		totalSectors = 32768 // 16 MiB
		clusterSects = 8     // 4 KiB clusters
		clusterBytes = clusterSects * 512
		reserved     = 1
		fats         = 2
		fatSects     = 16
		rootEntries  = 512
		rootSects    = rootEntries * 32 / 512
		dataStart    = (reserved + fats*fatSects + rootSects) * 512
	)
	img := make([]byte, totalSectors*512)
	binary.LittleEndian.PutUint16(img[11:], 512)
	img[13] = clusterSects
	binary.LittleEndian.PutUint16(img[14:], reserved)
	img[16] = fats
	binary.LittleEndian.PutUint16(img[17:], rootEntries)
	binary.LittleEndian.PutUint16(img[19:], totalSectors)
	binary.LittleEndian.PutUint16(img[22:], fatSects)
	img[510], img[511] = 0x55, 0xaa

	fatOff := reserved * 512
	binary.LittleEndian.PutUint16(img[fatOff:], 0xfff8)
	binary.LittleEndian.PutUint16(img[fatOff+2:], 0xffff)

	rootOff := (reserved + fats*fatSects) * 512
	nextCluster := uint16(2)
	entryIdx := 0

	for name, content := range files {
		startCluster := nextCluster
		clusters := (len(content) + clusterBytes - 1) / clusterBytes
		if clusters == 0 {
			clusters = 1
		}
		for c := 0; c < clusters; c++ {
			cur := startCluster + uint16(c)
			next := uint16(0xffff)
			if c+1 < clusters {
				next = cur + 1
			}
			binary.LittleEndian.PutUint16(img[fatOff+int(cur)*2:], next)
			off := dataStart + int(cur-2)*clusterBytes
			end := min(len(content), (c+1)*clusterBytes)
			if c*clusterBytes < len(content) {
				copy(img[off:], content[c*clusterBytes:end])
			}
		}
		nextCluster += uint16(clusters)

		// Write LFN entry + 8.3 entry.
		short := [11]byte{' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' '}
		base, ext, hasExt := strings.Cut(strings.ToUpper(name), ".")
		if len(base) > 8 {
			base = base[:6] + "~" + string(byte('1'+entryIdx))
		}
		copy(short[:8], base)
		if hasExt {
			if len(ext) > 3 {
				ext = ext[:3]
			}
			copy(short[8:11], ext)
		}
		var checksum byte
		for _, ch := range short {
			checksum = (checksum >> 1) | (checksum << 7)
			checksum += ch
		}
		runes := []rune(name)
		parts := (len(runes) + 12) / 13
		for p := parts; p >= 1; p-- {
			lfn := img[rootOff+entryIdx*32 : rootOff+(entryIdx+1)*32]
			entryIdx++
			ord := byte(p)
			if p == parts {
				ord |= 0x40
			}
			lfn[0] = ord
			lfn[11] = 0x0f
			lfn[13] = checksum
			var chars [13]uint16
			for j := 0; j < 13; j++ {
				idx := (p-1)*13 + j
				if idx < len(runes) {
					chars[j] = uint16(runes[idx])
				} else if idx == len(runes) {
					chars[j] = 0x0000
				} else {
					chars[j] = 0xffff
				}
			}
			for j := 0; j < 5; j++ {
				binary.LittleEndian.PutUint16(lfn[1+j*2:], chars[j])
			}
			for j := 0; j < 6; j++ {
				binary.LittleEndian.PutUint16(lfn[14+j*2:], chars[5+j])
			}
			for j := 0; j < 2; j++ {
				binary.LittleEndian.PutUint16(lfn[28+j*2:], chars[11+j])
			}
		}

		e := img[rootOff+entryIdx*32 : rootOff+(entryIdx+1)*32]
		entryIdx++
		copy(e[:11], short[:])
		e[11] = 0x20
		binary.LittleEndian.PutUint16(e[26:], startCluster)
		binary.LittleEndian.PutUint32(e[28:], uint32(len(content)))
	}

	// Copy FAT1 -> FAT2.
	copy(img[fatOff+fatSects*512:fatOff+2*fatSects*512], img[fatOff:fatOff+fatSects*512])
	return img
}

func TestNanokvmUpgradeFrom010Legacy32MiBPreservesFIPAndMigratesEnv(t *testing.T) {
	root := t.TempDir()
	bootMount := filepath.Join(root, "boot")
	if err := os.MkdirAll(bootMount, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "proc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/mounts"), []byte("/dev/mmcblk0p2 /rofs squashfs ro 0 0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	origFIP := []byte("original-010-fip-must-never-change")
	if err := os.WriteFile(filepath.Join(bootMount, "fip.bin"), origFIP, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, "build-id-a"), []byte("0.1.0-onekvm-nanokvm-r1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, "boot-b.itb"), []byte("old-b-fit"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, "boot_retry_time.txt"), []byte("1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	origEnv := "boot_slot=A\nbootfile=boot.sd\nroot=root=/dev/mmcblk0p2 rootfstype=squashfs ro rootwait rauc.slot=A onekvm.build-id=0.1.0-onekvm-nanokvm-r1\nrauc_state_A=good\nrauc_state_B=good\nothbootargs=earlycon=sbi loglevel=7 systemd.show_status=yes overlayrootrwdev=/dev/mmcblk0p4 overlayrootfstype=ext4\nsdboot=mmc dev 0; fatload mmc 0:1 ${uImage_addr} ${bootfile}\n\x00"
	if err := os.WriteFile(filepath.Join(bootMount, "uEnv.txt"), []byte(origEnv), 0644); err != nil {
		t.Fatal(err)
	}

	// Build a compact 0.2.0 carrier image (single boot.sd + bootclone=A + squashfs root).
	newFIT := testFIT()
	newBuild := "0.2.0-onekvm-nanokvm-r50"
	newRecovery := []byte("PK\x03\x04new-recovery-zip")
	fatBytes := buildTestFAT16(t, map[string][]byte{
		"boot.sd":      newFIT,
		"bootclone":    []byte("A\n"),
		"build-id-a":   []byte(newBuild + "\n"),
		"build-id-b":   []byte(newBuild + "\n"),
		"recovery.zip": newRecovery,
	})
	rootPayload := make([]byte, 8192)
	copy(rootPayload, "hsqs")
	binary.LittleEndian.PutUint64(rootPayload[40:], 8192)
	copy(rootPayload[64:], "new-020-rootfs-content")

	bootStart := int64(1)
	bootSectors := int64(len(fatBytes) / 512)
	rootStart := (bootStart + bootSectors + 2047) / 2048 * 2048
	imgPath := filepath.Join(t.TempDir(), "020.img")
	imgFile, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer imgFile.Close()
	payloadSize := rootStart*512 + int64(len(rootPayload))
	if err := imgFile.Truncate(payloadSize); err != nil {
		t.Fatal(err)
	}
	if _, err := imgFile.WriteAt(fatBytes, bootStart*512); err != nil {
		t.Fatal(err)
	}
	if _, err := imgFile.WriteAt(rootPayload, rootStart*512); err != nil {
		t.Fatal(err)
	}

	targetSlotFile := filepath.Join(t.TempDir(), "mmcblk0p3")
	if err := os.WriteFile(targetSlotFile, make([]byte, 16384), 0600); err != nil {
		t.Fatal(err)
	}

	d := installer.Device{
		Profile:     "nanokvm",
		Reinstall:   true,
		BootMount:   bootMount,
		BootSectors: nanokvmLegacyBootSectors, // 32 MiB legacy 0.1.0 FAT
	}
	slots := installer.SlotState{
		CurrentSlot:    "A",
		TargetSlot:     "B",
		CurrentDevice:  "/dev/mmcblk0p2",
		TargetDevice:   targetSlotFile,
		TargetSectors:  installer.MinRootSlotSectors,
		CurrentVersion: "0.1.0",
		CurrentBuild:   "0.1.0-onekvm-nanokvm-r1",
	}
	info := installer.Image{
		Profile:     "nanokvm",
		BuildID:     newBuild,
		PayloadSize: payloadSize,
		BootStart:   bootStart,
		BootSectors: bootSectors,
		RootStart:   rootStart,
		RootSectors: int64(len(rootPayload) / 512),
		RootBytes:   int64(len(rootPayload)),
		RootFSType:  "squashfs",
	}

	var seenSteps []string
	var markedBad bool
	err = (Machine{}).UpgradeSlot(context.Background(), root, d, slots, imgFile, info, func(label string, op func(installer.Progress) error) error {
		seenSteps = append(seenSteps, label)
		if label == "op.upgrade_rootfs" {
			// Verify slot B was already marked bad before rootfs write started.
			envNow, _ := os.ReadFile(filepath.Join(bootMount, "uEnv.txt"))
			markedBad = bytes.Contains(envNow, []byte("rauc_state_B=bad")) && bytes.Contains(envNow, []byte("boot_slot=A"))
		}
		return op(nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !markedBad {
		t.Fatal("target slot B was not marked bad before writing rootfs")
	}
	if strings.Join(seenSteps, ",") != "op.upgrade_mark,op.upgrade_rootfs,op.upgrade_boot,op.upgrade_switch" {
		t.Fatalf("unexpected upgrade steps: %v", seenSteps)
	}

	// Verify rootfs written accurately.
	gotRoot, err := os.ReadFile(targetSlotFile)
	if err != nil || !bytes.Equal(gotRoot[:len(rootPayload)], rootPayload) {
		t.Fatalf("slot B rootfs mismatch (%v)", err)
	}
	// Verify boot-b.itb, build-id-b, recovery.zip, and .image-refresh-pending.
	if gotFIT, err := os.ReadFile(filepath.Join(bootMount, "boot-b.itb")); err != nil || !bytes.Equal(gotFIT, newFIT) {
		t.Fatalf("boot-b.itb mismatch (%v)", err)
	}
	if gotID, err := os.ReadFile(filepath.Join(bootMount, "build-id-b")); err != nil || string(gotID) != newBuild+"\n" {
		t.Fatalf("build-id-b = %q", gotID)
	}
	if gotRec, err := os.ReadFile(filepath.Join(bootMount, "recovery.zip")); err != nil || !bytes.Equal(gotRec, newRecovery) {
		t.Fatalf("recovery.zip mismatch (%v)", err)
	}
	if gotRef, err := os.ReadFile(filepath.Join(root, "mnt/storage/onekvm/.image-refresh-pending")); err != nil || string(gotRef) != newBuild+"\n" {
		t.Fatalf(".image-refresh-pending = %q", gotRef)
	}
	// boot_retry_time.txt cleared.
	if _, err := os.Stat(filepath.Join(bootMount, "boot_retry_time.txt")); !os.IsNotExist(err) {
		t.Fatal("boot_retry_time.txt was not cleared")
	}
	// FIP completely untouched!
	if gotFIP, err := os.ReadFile(filepath.Join(bootMount, "fip.bin")); err != nil || !bytes.Equal(gotFIP, origFIP) {
		t.Fatal("fip.bin was modified during upgrade")
	}
	// Final uEnv.txt switched to B, trailing NUL preserved, bootargs migrated, ext4 kept.
	finalEnv, err := os.ReadFile(filepath.Join(bootMount, "uEnv.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(finalEnv) == 0 || finalEnv[len(finalEnv)-1] != 0 {
		t.Fatal("uEnv.txt missing trailing NUL byte")
	}
	envText := string(finalEnv)
	for _, want := range []string{
		"boot_slot=B\n",
		"bootfile=boot-b.itb\n",
		"root=root=" + targetSlotFile + " rootfstype=squashfs ro rootwait rauc.slot=B onekvm.build-id=" + newBuild + "\n",
		"rauc_state_A=good\n",
		"rauc_state_B=good\n",
		"loglevel=4",
		"systemd.show_status=auto",
		"overlayrootfstype=ext4",
	} {
		if !strings.Contains(envText, want) {
			t.Fatalf("uEnv.txt missing %q:\n%s", want, envText)
		}
	}
}
