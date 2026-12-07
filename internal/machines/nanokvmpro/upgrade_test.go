package nanokvmpro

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

func buildProTestFAT16(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	const (
		totalSectors = 32768
		clusterSects = 8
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
	copy(img[fatOff+fatSects*512:fatOff+2*fatSects*512], img[fatOff:fatOff+fatSects*512])
	return img
}

func proTestDTB() []byte {
	dtb := make([]byte, 64)
	binary.BigEndian.PutUint32(dtb[0:], 0xd00dfeed)
	binary.BigEndian.PutUint32(dtb[4:], uint32(len(dtb)))
	return dtb
}

func TestProSDUpgradeWritesInactiveSlotAndActivatesBootScript(t *testing.T) {
	root := t.TempDir()
	bootMount := filepath.Join(root, "boot")
	if err := os.MkdirAll(bootMount, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "proc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "mnt/storage"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/cmdline"), []byte("root=PARTUUID=4f4b5650-02 rauc.slot=A overlayrootisolated=A\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, "state-A"), []byte("good\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, "state-B"), []byte("good\n"), 0644); err != nil {
		t.Fatal(err)
	}

	newKernel := proTestRawKernel()
	newDTB := proTestDTB()
	newInitrd := ramdiskImage([]byte("pro-initramfs-payload"))
	bootBScr, err := proScript("mmc dev 1\nfatload mmc 1:1 0x41000000 Image-b\nbooti 0x41000000\n")
	if err != nil {
		t.Fatal(err)
	}
	newBuild := "0.2.0-onekvm-nanokvm-pro-r55"
	fatBytes := buildProTestFAT16(t, map[string][]byte{
		"image-format":     []byte("pro-sd\n"),
		"Image-a":          newKernel,
		"ax630c-a.dtb":     newDTB,
		"initramfs-a.uimg": newInitrd,
		"boot-b.scr":       bootBScr,
		"build-id-b":       []byte(newBuild + "\n"),
		"recovery.zip":     []byte("PK\x03\x04pro-recovery"),
	})
	rootPayload := make([]byte, 8192)
	copy(rootPayload, "hsqs")
	binary.LittleEndian.PutUint64(rootPayload[40:], 8192)

	bootStart := int64(2048)
	bootSectors := int64(len(fatBytes) / 512)
	rootStart := (bootStart + bootSectors + 2047) / 2048 * 2048
	imgPath := filepath.Join(t.TempDir(), "pro-sd.img")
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

	targetSlotFile := filepath.Join(t.TempDir(), "mmcblk1p3")
	if err := os.WriteFile(targetSlotFile, make([]byte, 16384), 0600); err != nil {
		t.Fatal(err)
	}

	d := installer.Device{Profile: "pro-sd", Reinstall: true, BootMount: bootMount, BootStart: 2048, BootSectors: proBootSectors}
	slots := installer.SlotState{CurrentSlot: "A", TargetSlot: "B", CurrentDevice: "/dev/mmcblk1p2", TargetDevice: targetSlotFile, TargetSectors: installer.MinRootSlotSectors}
	info := installer.Image{Profile: "pro-sd", BuildID: newBuild, PayloadSize: payloadSize, BootStart: bootStart, BootSectors: bootSectors, RootStart: rootStart, RootSectors: 16, RootBytes: 8192, RootFSType: "squashfs"}

	var markedBad bool
	err = (Machine{media: "sd"}).UpgradeSlot(context.Background(), root, d, slots, imgFile, info, func(label string, op func(installer.Progress) error) error {
		if label == "op.upgrade_rootfs" {
			st, _ := os.ReadFile(filepath.Join(bootMount, "state-B"))
			markedBad = strings.TrimSpace(string(st)) == "bad"
		}
		return op(nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !markedBad {
		t.Fatal("state-B was not marked bad before writing rootfs")
	}
	if st, _ := os.ReadFile(filepath.Join(bootMount, "state-B")); strings.TrimSpace(string(st)) != "good" {
		t.Fatalf("state-B = %q, want good", st)
	}
	if scr, _ := os.ReadFile(filepath.Join(bootMount, "boot.scr")); !bytes.Equal(scr, bootBScr) {
		t.Fatal("boot.scr was not switched to boot-b.scr")
	}
	if legacy, _ := os.ReadFile(filepath.Join(root, "mnt/storage/.legacy-active-slot")); strings.TrimSpace(string(legacy)) != "A" {
		t.Fatalf(".legacy-active-slot = %q, want A", legacy)
	}
	if ref, _ := os.ReadFile(filepath.Join(root, "mnt/storage/onekvm/.image-refresh-pending")); strings.TrimSpace(string(ref)) != newBuild {
		t.Fatalf(".image-refresh-pending = %q", ref)
	}
}

func TestValidateInstalledAcceptsModernProEMMCLayout(t *testing.T) {
	root := proFixture(t)
	size := int64(16777216)
	dataStart := proModernRootStart + 2*262144
	for path, value := range map[string]string{
		"sys/class/block/mmcblk0/device/cid":  strings.Repeat("2", 32),
		"etc/os-release":                      "ID=onekvm\n",
		"proc/cmdline":                        "root=PARTLABEL=pro-rootfs-a rauc.slot=A onekvm.media=pro-emmc",
		"proc/mounts":                         "overlay / overlay rw 0 0\n/dev/mmcblk0p2 /mnt/.rofs squashfs ro 0 0\n/dev/mmcblk0p1 /boot vfat rw 0 0\n/dev/mmcblk0p4 /mnt/storage f2fs rw 0 0\n",
		"proc/self/mountinfo":                 "28 27 179:4 /storage /mnt/storage rw - f2fs /dev/mmcblk0p4 rw\n",
		"sys/class/block/mmcblk0/device/type": "MMC",
		"sys/class/block/mmcblk0/size":        "16777216",
		"sys/class/block/mmcblk0p1/start":     "40960",
		"sys/class/block/mmcblk0p1/size":      "262144",
		"sys/class/block/mmcblk0p4/start":     "827392",
		"sys/class/block/mmcblk0p4/size":      "15949824",
		"sys/class/block/mmcblk0p2/uevent":    "PARTNAME=pro-rootfs-a\n",
	} {
		put(t, root, path, value)
	}
	_ = size
	_ = dataStart
	d, err := (Machine{media: "emmc"}).Probe(root)
	if err != nil || !d.Reinstall || d.BootStart != proModernBootStart {
		t.Fatalf("modern Pro eMMC probe failed: %+v %v", d, err)
	}
}
