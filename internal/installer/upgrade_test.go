package installer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestProbeABSlotsSupports010And020Layouts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rofsMount string
		slot      string
		rootPart  string
		wantSlot  string
		wantDev   string
		version   string
	}{
		{"0.1.0-slotA", "/rofs", "A", "mmcblk0p2", "B", "/dev/mmcblk0p3", "0.1.0"},
		{"0.2.0-slotB", "/mnt/.rofs", "B", "mmcblk0p3", "A", "/dev/mmcblk0p2", "0.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(rel, content string) {
				p := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			write("proc/cmdline", "root=PARTUUID=4f4b564d-0"+tc.rootPart[len(tc.rootPart)-1:]+" rauc.slot="+tc.slot+" onekvm.build-id="+tc.version+"-onekvm-nanokvm-r1\n")
			write("proc/mounts", "overlay / overlay rw 0 0\n/dev/"+tc.rootPart+" "+tc.rofsMount+" squashfs ro 0 0\n/dev/mmcblk0p1 /boot vfat rw 0 0\n/dev/mmcblk0p4 /mnt/storage ext4 rw 0 0\n")
			write("etc/os-release", "ID=onekvm\nVERSION_ID="+tc.version+"\n")
			write("sys/class/block/mmcblk0p2/size", strconv.FormatInt(MinRootSlotSectors, 10)+"\n")
			write("sys/class/block/mmcblk0p3/size", strconv.FormatInt(MinRootSlotSectors, 10)+"\n")

			d := Device{Profile: "nanokvm", Reinstall: true, Disk: "/dev/mmcblk0"}
			slots, err := ProbeABSlots(root, d)
			if err != nil {
				t.Fatal(err)
			}
			if slots.CurrentSlot != tc.slot || slots.TargetSlot != tc.wantSlot || slots.TargetDevice != tc.wantDev || slots.CurrentVersion != tc.version {
				t.Fatalf("unexpected slots: %+v", slots)
			}

			write("proc/mounts", "overlay / overlay rw 0 0\n/dev/dm-0 "+tc.rofsMount+" squashfs ro 0 0\n")
			write("sys/class/block/dm-0/dm/name", "onekvm-root\n")
			write("sys/class/block/dm-0/slaves/"+tc.rootPart+"/dev", "179:2\n")
			if mapped, err := ProbeABSlots(root, d); err != nil || mapped.TargetDevice != tc.wantDev {
				t.Fatalf("cannot resolve protected root: %+v %v", mapped, err)
			}
			write("sys/class/block/dm-0/slaves/mmcblk0p4/dev", "179:4\n")
			if _, err := ProbeABSlots(root, d); err == nil {
				t.Fatal("accepted ambiguous mapping")
			}

			// Reject when inactive slot is mounted.
			write("proc/mounts", "overlay / overlay rw 0 0\n/dev/"+tc.rootPart+" "+tc.rofsMount+" squashfs ro 0 0\n"+tc.wantDev+" /mnt/other squashfs ro 0 0\n")
			if _, err := ProbeABSlots(root, d); err == nil {
				t.Fatal("accepted mounted inactive slot")
			}
		})
	}
}

func TestProbeABSlotsChecksPhysicalRootAgainstMountedMapping(t *testing.T) {
	for _, tc := range []struct {
		name, device, dmName, slave string
		allow                       bool
	}{
		{"plain", "/dev/mmcblk0p3", "", "", true},
		{"mapped", "/dev/dm-0", "onekvm-root", "mmcblk0p3", true},
		{"alias", "/dev/mapper/onekvm-root", "onekvm-root", "mmcblk0p3", true},
		{"wrong-slot", "/dev/dm-0", "onekvm-root", "mmcblk0p2", false},
		{"wrong-name", "/dev/dm-0", "unrelated", "mmcblk0p3", false},
		{"unknown-alias", "/dev/mapper/other", "onekvm-root", "mmcblk0p3", false},
		{"wrong-plain", "/dev/mmcblk0p2", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "proc/cmdline", "root=/dev/mmcblk0p3 rauc.slot=B")
			put(t, root, "proc/mounts", "overlay / overlay rw 0 0\n"+tc.device+" /mnt/.rofs squashfs ro 0 0\n")
			put(t, root, "sys/class/block/mmcblk0p2/size", "262144")
			if tc.dmName != "" {
				put(t, root, "sys/class/block/dm-0/dm/name", tc.dmName)
				put(t, root, "sys/class/block/dm-0/slaves/"+tc.slave+"/dev", "179:3")
				if err := os.MkdirAll(filepath.Join(root, "dev/mapper"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../dm-0", filepath.Join(root, "dev/mapper/onekvm-root")); err != nil {
					t.Fatal(err)
				}
			}
			d := Device{Profile: "nanokvm", Reinstall: true, Disk: "/dev/mmcblk0"}
			slots, err := ProbeABSlots(root, d)
			if (err == nil) != tc.allow || (tc.allow && slots.TargetSlot != "A") {
				t.Fatalf("unexpected slot selection: %+v %v", slots, err)
			}
			if tc.allow {
				put(t, root, "sys/class/block/mmcblk0p2/holders/dm-1/dev", "253:1")
				if _, err := ProbeABSlots(root, d); err == nil {
					t.Fatal("accepted inactive slot held by a mapper")
				}
			}
		})
	}
}

func TestWriteRootSlotVerifiesReadback(t *testing.T) {
	imgPath := signedFixture(t)
	info, err := Verify(imgPath, "nanokvm", 512*MiB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.RootStart != 75776 || info.RootBytes != 8192 || info.RootFSType != "squashfs" {
		t.Fatalf("unexpected image root metadata: %+v", info)
	}
	imgFile, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer imgFile.Close()

	slotFile := filepath.Join(t.TempDir(), "slot-b")
	if err := os.WriteFile(slotFile, make([]byte, 16*1024), 0600); err != nil {
		t.Fatal(err)
	}
	var lastDone, lastTotal int64
	gotHash, err := WriteRootSlot(slotFile, imgFile, info, 32, func(done, total int64) {
		lastDone, lastTotal = done, total
	})
	if err != nil {
		t.Fatal(err)
	}
	if lastDone != lastTotal || lastTotal != 16384 {
		t.Fatalf("unexpected progress %d/%d", lastDone, lastTotal)
	}
	written, err := os.ReadFile(slotFile)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(written[:8192])
	if gotHash != hex.EncodeToString(want[:]) || !bytes.HasPrefix(written, []byte("hsqs")) {
		t.Fatalf("written slot hash mismatch: %s", gotHash)
	}

	// Reject slot smaller than rootfs.
	if _, err := WriteRootSlot(slotFile, imgFile, info, 8, nil); err == nil {
		t.Fatal("accepted undersized slot")
	}
}

func TestWriteBootFileAtomicAndInPlace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "boot-b.itb")
	if err := WriteBootFile(path, []byte("initial-fit-payload"), false); err != nil {
		t.Fatal(err)
	}
	if err := WriteBootFile(path, []byte("updated-inplace-fit"), true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "updated-inplace-fit" {
		t.Fatalf("unexpected boot file contents: %q (%v)", got, err)
	}
}

func TestVerifyModernProEMMCImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pro-emmc-modern.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	rootStart := int64(303104)
	rootOff := rootStart * 512
	payload := rootOff + 8192
	if err := f.Truncate(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(squashRoot(8192), rootOff); err != nil {
		t.Fatal(err)
	}
	f.Close()

	// Append metadata trailer + publisher signature.
	raw, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := raw.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, MiB)
	rem := payload
	for rem > 0 {
		n, rerr := raw.Read(buf[:min(rem, int64(len(buf)))])
		if n > 0 {
			h.Write(buf[:n])
			rem -= int64(n)
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
	}
	meta := make([]byte, 480)
	copy(meta, trailerMagic)
	meta[16] = 1
	meta[18] = 0xe0
	meta[19] = 1
	meta[20] = 3
	meta[21] = 2
	for i := 0; i < 8; i++ {
		meta[24+i] = byte(uint64(payload) >> (8 * i))
	}
	meta[32] = 96
	copy(meta[36:], h.Sum(nil))
	copy(meta[68:], "0.2.0-onekvm-nanokvm-pro-r55")
	meta[164] = byte(len("onekvm-nanokvm-pro"))
	copy(meta[168:], "onekvm-nanokvm-pro")
	h.Write(meta)
	if _, err := raw.WriteAt(append(meta, h.Sum(nil)...), payload); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	signed := signFixture(t, path, "pro-emmc", testPublisher(t))
	info, err := Verify(signed, "pro-emmc", 512*MiB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.BootStart != 40960 || info.RootStart != 303104 || info.RootBytes != 8192 || info.RootFSType != "squashfs" {
		t.Fatalf("unexpected modern pro-emmc metadata: %+v", info)
	}
}
