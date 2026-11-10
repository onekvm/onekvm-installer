package nanokvm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
)

func newcEntry(name string, mode int, data []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x", 1, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
	b.WriteString(name)
	b.WriteByte(0)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	b.Write(data)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func testArchive(module []byte) []byte {
	var a []byte
	a = append(a, newcEntry("usr", 040755, nil)...)
	a = append(a, newcEntry("./"+installingOLEDPath, 0100644, module)...)
	return append(a, newcEntry("TRAILER!!!", 0, nil)...)
}

func TestInstallingOLEDModuleFromGzipArchive(t *testing.T) {
	module := append([]byte("\x7fELF"), bytes.Repeat([]byte("module"), 100)...)
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write(testArchive(module))
	w.Close()
	if got := installingOLEDModule(z.Bytes()); !bytes.Equal(got, module) {
		t.Fatalf("module not extracted: %d bytes", len(got))
	}
	if got := installingOLEDModule(testArchive([]byte("not an ELF"))); got != nil {
		t.Fatal("non-ELF module accepted")
	}
}

func TestLZ4BlockOverlappingMatch(t *testing.T) {
	// "ab" literals, an 8-byte match at offset 2 (token 4 + minimum 4), then "c".
	block := []byte{0x24, 'a', 'b', 2, 0, 0x10, 'c'}
	got, err := lz4Block(nil, block)
	if err != nil || string(got) != "abababababc" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := lz4Block(nil, []byte{0x10, 'a', 9, 0}); err == nil {
		t.Fatal("offset before the block accepted")
	}
}

func TestRecoveryOLEDState(t *testing.T) {
	for state, want := range map[string]string{
		"preparing": "install 0", "writing": "write 0", "finishing": "write 100", "error": "error 0",
		"reading 5": "read 5", "checking 100": "check 100", "writing 42": "write 42",
		"writing 101": "", "unknown 5": "", "reading x": "",
	} {
		if got := recoveryOLEDState(state); got != want {
			t.Errorf("%q: got %q, want %q", state, got, want)
		}
	}
}

// ONEKVM_TEST_FIT points at a real image boot FIT for an end-to-end check.
func TestInstallingOLEDModuleFromImageFIT(t *testing.T) {
	path := os.Getenv("ONEKVM_TEST_FIT")
	if path == "" {
		t.Skip("ONEKVM_TEST_FIT not set")
	}
	fit, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var module []byte
	if _, err := rewriteFITRamdisk(fit, func(native []byte) []byte { module = installingOLEDModule(native); return native }); err != nil {
		t.Fatal(err)
	}
	if module == nil || !strings.Contains(string(module), "vermagic=") {
		t.Fatal("module missing from image FIT")
	}
	sum := sha256.Sum256(module)
	t.Logf("module %d bytes sha256 %s", len(module), hex.EncodeToString(sum[:]))
}
