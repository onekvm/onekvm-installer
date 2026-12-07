package installer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestFixUpgradePermissionsRepairsAppDataDirsOpkgAndLegacyConfig(t *testing.T) {
	root := t.TempDir()
	gid := os.Getegid()

	// Seed /etc/group mapping onekvm-extension to the current test process's GID
	// so non-root tests verify exact GID matching without requiring chown.
	etcDir := filepath.Join(root, "etc")
	if err := os.MkdirAll(etcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "group"), []byte(fmt.Sprintf("root:x:0:\nonekvm-extension:x:%d:\n", gid)), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Installed app data with 0700 nested dir & 0600 file (r47 / Pro r53 bug).
	appInstallDir := filepath.Join(root, "data/onekvm/apps/uu-remote")
	appDataDir := filepath.Join(root, "data/onekvm/app-data/uu-remote")
	nestedDir := filepath.Join(appDataDir, "nested")
	secretFile := filepath.Join(nestedDir, "account.json")
	if err := os.MkdirAll(appInstallDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte(`{"id":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Make nested dir 0700 (readable/writable by owner in test, missing group rx).
	if err := os.Chmod(nestedDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Symlink inside app-data must not be followed.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(appDataDir, "link")); err != nil {
		t.Fatal(err)
	}

	// 2. Narrowed system dirs (/mnt/storage/onekvm/config via symlink /etc/onekvm) + extensions dir.
	cfgTarget := filepath.Join(root, "mnt/storage/onekvm/config")
	extDir := filepath.Join(cfgTarget, "extensions")
	if err := os.MkdirAll(extDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfgTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/mnt/storage/onekvm/config", filepath.Join(etcDir, "onekvm")); err != nil {
		t.Fatal(err)
	}

	// 3. Schema 16 0.1.0 config with null network lists and loose 0644 permissions.
	legacyCfg := []byte(`{"schema_version":16,"auth":{"users":[{"username":"admin"}]},"network":{"device":"eth0","ipv4_mode":"static","ipv4_address":"10.0.0.5/24","interfaces":null,"wireguard":null,"dns":null,"static_routes":null},"system":{"timezone":"UTC"}}`)
	cfgPath := filepath.Join(cfgTarget, "config.json")
	if err := os.WriteFile(cfgPath, legacyCfg, 0644); err != nil {
		t.Fatal(err)
	}

	// 4. /etc/opkg flattened to 0755 while owned by onekvm-extension group.
	opkgDir := filepath.Join(etcDir, "opkg")
	if err := os.MkdirAll(opkgDir, 0755); err != nil {
		t.Fatal(err)
	}

	report, err := FixUpgradePermissions(root)
	if err != nil {
		t.Fatal(err)
	}
	if report.AppDataFixed < 2 || report.SystemDirsFixed < 1 || !report.OpkgFixed || !report.ConfigMigrated {
		t.Fatalf("unexpected repair report: %+v", report)
	}

	// Verify nested dir now has group rx (0750) and file has group r (0640).
	if info, err := os.Stat(nestedDir); err != nil || info.Mode().Perm() != 0750 {
		t.Fatalf("nested app-data dir mode = %o, want 0750 (%v)", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(secretFile); err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("app-data file mode = %o, want 0640 (%v)", info.Mode().Perm(), err)
	}
	// Symlink target outside app-data must remain untouched (0600).
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("followed symlink outside app-data: %o (%v)", info.Mode().Perm(), err)
	}
	// /mnt/storage/onekvm/config repaired to 0755, extensions kept private 0700.
	if info, err := os.Stat(cfgTarget); err != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("config dir mode = %o, want 0755", info.Mode().Perm())
	}
	if info, err := os.Stat(extDir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("extensions dir mode = %o, want 0700", info.Mode().Perm())
	}
	// /etc/opkg restored to 1775.
	if info, err := os.Stat(opkgDir); err != nil || info.Mode()&(os.ModeSticky|0777) != (os.ModeSticky|0775) {
		t.Fatalf("opkg dir mode = %v, want sticky 0775", info.Mode())
	}
	// config.json protected 0600 and null lists migrated to [].
	if info, err := os.Stat(cfgPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config.json mode = %o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Network map[string]any `json:"network"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"interfaces", "wireguard", "dns", "static_routes"} {
		arr, ok := parsed.Network[field].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("network.%s was not migrated to []: %#v", field, parsed.Network[field])
		}
	}

	// Second pass must be completely idempotent (0 changes).
	second, err := FixUpgradePermissions(root)
	if err != nil {
		t.Fatal(err)
	}
	if second.Total() != 0 {
		t.Fatalf("second pass was not idempotent: %+v", second)
	}
}

func TestSystemConfigurationMigratesLegacy010NullNetworkLists(t *testing.T) {
	legacy := []byte(`{"schema_version":16,"auth":{"users":[{"username":"admin"}]},"network":{"device":"eth0","ipv4_mode":"static","ipv4_address":"10.0.0.9/24","interfaces":null,"dns":null},"system":{"timezone":"UTC"}}`)
	sanitized, access, _, err := systemConfiguration(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sanitized, []byte(`"interfaces":null`)) || bytes.Contains(sanitized, []byte(`"dns":null`)) {
		t.Fatalf("retained null lists: %s", sanitized)
	}
	if access.Network.Address != "10.0.0.9/24" || access.Username != "admin" {
		t.Fatalf("lost access info: %+v", access)
	}
}

func TestLegacyMigrationDoesNotAlterSchema17Plus(t *testing.T) {
	modern := []byte(`{"schema_version":36,"auth":{"users":[{"username":"admin"}]},"network":{"device":"eth0","interfaces":null},"system":{"timezone":"UTC"}}`)
	out, changed, err := migrateLegacyConfigBytes(modern)
	if err != nil || changed || !bytes.Equal(out, modern) {
		t.Fatalf("modified schema 36 config: changed=%v err=%v", changed, err)
	}
}
