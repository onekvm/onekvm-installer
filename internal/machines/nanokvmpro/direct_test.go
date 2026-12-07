package nanokvmpro

import (
	"crypto/sha256"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

func squashHeader() []byte {
	header := make([]byte, 48)
	copy(header, "hsqs")
	binary.LittleEndian.PutUint64(header[40:], 8192)
	return header
}

func erofsHeader() []byte {
	header := make([]byte, 1024+128)
	binary.LittleEndian.PutUint32(header[1024:], 0xE0F5E1E2)
	header[1024+12] = 12
	binary.LittleEndian.PutUint32(header[1024+36:], 2)
	return header
}

func testImage(t *testing.T, profile string) *os.File {
	return testImageRoot(t, profile, squashHeader())
}

func testImageRoot(t *testing.T, profile string, header []byte) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "image.img"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	root, payload := int64(17*installer.MiB), int64(17*installer.MiB+8192)
	id, media := byte(2), byte(1)
	if profile == "pro-emmc" {
		root = proRootStart * 512
		payload = root + 8192
		id, media = 3, 2
	}
	if err = f.Truncate(payload); err != nil {
		t.Fatal(err)
	}
	if profile == "pro-sd" {
		mbr := make([]byte, 512)
		mbr[446], mbr[450], mbr[466], mbr[510], mbr[511] = 128, 14, 131, 0x55, 0xaa
		for offset, value := range map[int]uint32{440: 0x4f4b5650, 454: 2048, 458: 32768, 470: uint32(root / 512), 474: 16} {
			binary.LittleEndian.PutUint32(mbr[offset:], value)
		}
		if _, err = f.WriteAt(mbr, 0); err != nil {
			t.Fatal(err)
		}
	}
	f.WriteAt(header, root)
	hash := sha256.New()
	if _, err = io.Copy(hash, io.NewSectionReader(f, 0, payload)); err != nil {
		t.Fatal(err)
	}
	meta := make([]byte, 480)
	copy(meta, "ONEKVM-IMG-META\x00")
	meta[20], meta[21] = id, media
	for offset, value := range map[int]uint16{16: 1, 18: 480, 32: 96, 164: uint16(len("onekvm-nanokvm-pro"))} {
		binary.LittleEndian.PutUint16(meta[offset:], value)
	}
	binary.LittleEndian.PutUint64(meta[24:], uint64(payload))
	copy(meta[36:], hash.Sum(nil))
	copy(meta[68:], "test-build")
	copy(meta[168:], "onekvm-nanokvm-pro")
	hash.Write(meta)
	if _, err = f.WriteAt(append(meta, hash.Sum(nil)...), payload); err != nil {
		t.Fatal(err)
	}
	return f
}
func TestDirectSDWritesOnlyVerifiedPayload(t *testing.T) {
	source := testImage(t, "pro-sd")
	st, _ := source.Stat()
	info, err := installer.VerifyStream(io.NewSectionReader(source, 0, st.Size()), "pro-sd", st.Size())
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.CreateTemp(t.TempDir(), "card")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	target.Truncate(st.Size() + 8)
	target.WriteAt([]byte("KEEP"), info.PayloadSize)
	machine := Machine{media: "sd"}
	if err := machine.WritePayload(target, source, info, nil); err != nil {
		t.Fatal(err)
	}
	after := make([]byte, 4)
	target.ReadAt(after, info.PayloadSize)
	if string(after) != "KEEP" {
		t.Fatal("wrote metadata trailer to SD")
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if err := machine.WritePayload(&corruptDisk{target}, source, info, nil); err == nil || !strings.Contains(err.Error(), "readback") {
		t.Fatal("missed readback failure", err)
	}
}

type corruptDisk struct{ *os.File }

func (f *corruptDisk) Sync() error { _, err := f.WriteAt([]byte{99}, 4096); return err }
func TestProEROFSImages(t *testing.T) {
	for _, profile := range []string{"pro-sd", "pro-emmc"} {
		source := testImageRoot(t, profile, erofsHeader())
		if _, err := installer.VerifyStream(source, profile, 512*installer.MiB); err != nil {
			t.Fatal(profile, err)
		}
	}
}

func TestProEMMCImageGeometry(t *testing.T) {
	source := testImage(t, "pro-emmc")
	info, err := installer.VerifyStream(source, "pro-emmc", 512*installer.MiB)
	if err != nil {
		t.Fatal(err)
	}
	if info.BootStart != proBootStart || info.BootSectors != proBootSectors {
		t.Fatal(info)
	}
	if _, err = source.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err = installer.VerifyStream(source, "pro-sd", 512*installer.MiB); err == nil {
		t.Fatal("accepted eMMC image for SD")
	}
	metadata, err := installer.ReadImageMetadata(source.Name())
	if err != nil || metadata.Profile != "pro-emmc" {
		t.Fatal(metadata, err)
	}
}
