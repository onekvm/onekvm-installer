package installer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserdataWriteLeaseNoOpWithoutProtocolMarker(t *testing.T) {
	root := t.TempDir()
	release, err := AcquireUserdataWriteLease(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestUserdataWriteLeaseRefCountAndCleanRelease(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, userdataWriteProtocolFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	logFile := filepath.Join(t.TempDir(), "lease.log")
	helper := filepath.Join(t.TempDir(), "mock-host")
	script := "#!/bin/sh\n" +
		"echo start:$1 >>" + logFile + "\n" +
		"printf 'ok\\n'\n" +
		"cat >/dev/null\n" +
		"echo stop >>" + logFile + "\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	oldHelper := userdataLeaseHelper
	userdataLeaseHelper = helper
	defer func() { userdataLeaseHelper = oldHelper }()

	r1, err := AcquireUserdataWriteLease(root)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := AcquireUserdataWriteLease(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := r2(); err != nil {
		t.Fatal(err)
	}
	// Still held by r1; helper must not have stopped yet.
	data, _ := os.ReadFile(logFile)
	if strings.Contains(string(data), "stop") {
		t.Fatalf("lease released while still referenced: %s", data)
	}
	if err := r1(); err != nil {
		t.Fatal(err)
	}
	// Calling release twice must be a safe no-op.
	if err := r1(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(data))
	if len(lines) != 2 || lines[0] != "start:storage-write-lease" || lines[1] != "stop" {
		t.Fatalf("unexpected lease lifecycle: %v", lines)
	}
}

func TestUserdataWriteLeaseRejectsBadReply(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, userdataWriteProtocolFile)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "bad-host")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf 'no\\n'\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	oldHelper := userdataLeaseHelper
	userdataLeaseHelper = helper
	defer func() { userdataLeaseHelper = oldHelper }()

	if _, err := AcquireUserdataWriteLease(root); err == nil {
		t.Fatal("accepted invalid lease reply")
	}
}
