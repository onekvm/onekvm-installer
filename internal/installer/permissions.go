package installer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// PermissionFixReport summarizes old-system permission and compatibility fixes
// applied before or during an upgrade.
type PermissionFixReport struct {
	AppDataFixed    int  `json:"app_data_fixed,omitempty"`
	SystemDirsFixed int  `json:"system_dirs_fixed,omitempty"`
	OpkgFixed       bool `json:"opkg_fixed,omitempty"`
	ConfigMigrated  bool `json:"config_migrated,omitempty"`
}

func (r PermissionFixReport) Total() int {
	n := r.AppDataFixed + r.SystemDirsFixed
	if r.OpkgFixed {
		n++
	}
	if r.ConfigMigrated {
		n++
	}
	return n
}

// FixUpgradePermissions repairs known permission issues on older OneKVM
// installations (0.1.0, NanoKVM 0.2.0-r47, NanoKVM Pro 0.2.0-r53, and older
// reinstall/network-prepare states):
//  1. Plugin app-data directories/files under /data/onekvm/app-data/<id> that
//     lack group read/traverse bits for onekvm-extension (causing tar
//     "Permission denied" during system update archiving).
//  2. System and overlay traversal directories (/etc, /etc/onekvm,
//     /mnt/storage, /mnt/storage/onekvm, /etc/systemd/...) that were narrowed
//     below 0755, blocking unprivileged system services.
//  3. /etc/opkg sticky+group-write permissions (1775) needed by opkg-admin
//     extensions when older Core versions flattened it to 0755 or 0700.
//  4. Legacy 0.1.0 (schema <= 16) null network lists in config.json.
func FixUpgradePermissions(root string) (PermissionFixReport, error) {
	if root == "" {
		root = "/"
	}
	var report PermissionFixReport
	extGID := lookupGroupID(root, "onekvm-extension")

	appFixed, err := fixAppDataPermissions(root, extGID)
	if err != nil {
		return report, err
	}
	report.AppDataFixed = appFixed

	dirFixed, err := fixSystemDirPermissions(root)
	if err != nil {
		return report, err
	}
	report.SystemDirsFixed = dirFixed

	opkgFixed, err := fixOpkgPermissions(root, extGID)
	if err != nil {
		return report, err
	}
	report.OpkgFixed = opkgFixed

	migrated, err := MigrateLegacyConfig(root)
	if err != nil {
		return report, err
	}
	report.ConfigMigrated = migrated

	return report, nil
}

func lookupGroupID(root, name string) int {
	data, err := os.ReadFile(filepath.Join(root, "etc/group"))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ":")
		if len(fields) >= 3 && fields[0] == name {
			if gid, err := strconv.Atoi(fields[2]); err == nil && gid >= 0 {
				return gid
			}
		}
	}
	return -1
}

func fixAppDataPermissions(root string, extGID int) (int, error) {
	appsDir := filepath.Join(root, "data/onekvm/apps")
	entries, err := os.ReadDir(appsDir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	appDataRoot := filepath.Join(root, "data/onekvm/app-data")
	fixed := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		target := filepath.Join(appDataRoot, name)
		info, err := os.Lstat(target)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fixed, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		n, err := walkFixAppData(target, extGID)
		fixed += n
		if err != nil {
			return fixed, err
		}
	}
	return fixed, nil
}

func walkFixAppData(path string, extGID int) (int, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, nil
	}
	fixed := 0
	if changed, err := fixAppDataEntry(path, info, extGID); err != nil {
		return fixed, err
	} else if changed {
		fixed++
	}
	if !info.IsDir() {
		return fixed, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fixed, err
	}
	for _, entry := range entries {
		n, err := walkFixAppData(filepath.Join(path, entry.Name()), extGID)
		fixed += n
		if err != nil {
			return fixed, err
		}
	}
	return fixed, nil
}

func fixAppDataEntry(path string, info os.FileInfo, extGID int) (bool, error) {
	mode := info.Mode()
	if !mode.IsDir() && !mode.IsRegular() {
		return false, nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, nil
	}
	perm := mode.Perm()
	want := perm
	if st.Uid == 0 {
		if mode.IsDir() {
			want |= 0500
		} else {
			want |= 0400
		}
	}
	// On r47 / Pro r53, update archiving runs without DAC capabilities in the
	// onekvm-extension supplementary group; entries owned by non-root accounts
	// with group onekvm-extension (or root) must grant group read/traverse.
	if st.Uid != 0 && (st.Gid == 0 || (extGID >= 0 && int(st.Gid) == extGID)) {
		if mode.IsDir() {
			want |= 0050
		} else {
			want |= 0040
		}
	} else if extGID >= 0 && int(st.Gid) == extGID {
		if mode.IsDir() {
			want |= 0050
		} else {
			want |= 0040
		}
	}
	if want == perm {
		return false, nil
	}
	// Preserve setuid/setgid/sticky bits while adding the missing read/traverse bits.
	special := mode & (os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
	if err := os.Chmod(path, special|want); err != nil {
		return false, fmt.Errorf("fix app-data permissions on %s: %w", path, err)
	}
	return true, nil
}

func fixSystemDirPermissions(root string) (int, error) {
	dirs := []string{
		"etc",
		"etc/onekvm",
		"etc/systemd",
		"etc/systemd/system",
		"etc/systemd/system/sockets.target.wants",
		"mnt/storage",
		"mnt/storage/onekvm",
		"mnt/storage/onekvm/config",
	}
	fixed := 0
	for _, rel := range dirs {
		path := filepath.Join(root, rel)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fixed, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Follow /etc/onekvm symlink only when it stays inside root.
			if rel == "etc/onekvm" {
				target, err := os.Readlink(path)
				if err == nil && filepath.IsAbs(target) {
					resolved := filepath.Join(root, strings.TrimPrefix(filepath.Clean(target), "/"))
					if rinfo, rerr := os.Lstat(resolved); rerr == nil && rinfo.IsDir() && rinfo.Mode()&os.ModeSymlink == 0 {
						if changed, cerr := ensureDirTraversable(resolved, rinfo); cerr != nil {
							return fixed, cerr
						} else if changed {
							fixed++
						}
					}
				}
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		changed, err := ensureDirTraversable(path, info)
		if err != nil {
			return fixed, err
		}
		if changed {
			fixed++
		}
	}
	// Ensure private config.json does not carry unexpected group/world bits.
	if cfgPath := resolveConfigPath(root); cfgPath != "" {
		if info, err := os.Stat(cfgPath); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0077 != 0 {
			if err := os.Chmod(cfgPath, 0600); err != nil {
				return fixed, fmt.Errorf("protect %s: %w", cfgPath, err)
			}
			fixed++
		}
	}
	return fixed, nil
}

func resolveConfigPath(root string) string {
	onekvmDir := filepath.Join(root, "etc/onekvm")
	if info, err := os.Lstat(onekvmDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if target, err := os.Readlink(onekvmDir); err == nil && filepath.IsAbs(target) {
			candidate := filepath.Join(root, strings.TrimPrefix(filepath.Clean(target), "/"), "config.json")
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	for _, rel := range []string{"etc/onekvm/config.json", "mnt/storage/onekvm/config/config.json", "var/lib/onekvm/config.json"} {
		candidate := filepath.Join(root, rel)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func ensureDirTraversable(path string, info os.FileInfo) (bool, error) {
	perm := info.Mode().Perm()
	want := perm | 0755
	if want == perm {
		return false, nil
	}
	special := info.Mode() & (os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
	if err := os.Chmod(path, special|want); err != nil {
		return false, fmt.Errorf("fix directory permissions on %s: %w", path, err)
	}
	return true, nil
}

func fixOpkgPermissions(root string, extGID int) (bool, error) {
	path := filepath.Join(root, "etc/opkg")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, nil
	}
	needsOpkgAdmin := extGID >= 0 && int(st.Gid) == extGID
	if !needsOpkgAdmin && extGID >= 0 {
		if _, err := os.Stat(filepath.Join(root, "data/onekvm/apps/plugin-marketplace")); err == nil {
			needsOpkgAdmin = true
		} else if matches, _ := filepath.Glob(filepath.Join(path, "onekvm-ext-*.conf")); len(matches) > 0 {
			needsOpkgAdmin = true
		}
	}
	if needsOpkgAdmin {
		changed := false
		if int(st.Gid) != extGID && os.Geteuid() == 0 {
			if err := os.Chown(path, 0, extGID); err != nil {
				return false, fmt.Errorf("chown %s: %w", path, err)
			}
			changed = true
		}
		want := os.ModeSticky | 0775
		if info.Mode()&(os.ModeSticky|0777) != want {
			if err := os.Chmod(path, want); err != nil {
				return false, fmt.Errorf("chmod %s: %w", path, err)
			}
			changed = true
		}
		return changed, nil
	}
	return ensureDirTraversable(path, info)
}

// MigrateLegacyConfig rewrites 0.1.0 (schema_version <= 16) null network list
// fields to empty arrays in /etc/onekvm/config.json so 0.2.0 Core accepts the
// configuration on first boot after upgrading.
func MigrateLegacyConfig(root string) (bool, error) {
	if root == "" {
		root = "/"
	}
	path := resolveConfigPath(root)
	if path == "" {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer clear(data)
	patched, changed, err := migrateLegacyConfigBytes(data)
	if err != nil || !changed {
		return false, err
	}
	defer clear(patched)
	if err := WritePrivate(path, patched); err != nil {
		return false, fmt.Errorf("save migrated configuration: %w", err)
	}
	return true, nil
}

var legacyNullNetworkFields = []string{"interfaces", "wireguard", "vpn", "dns", "static_routes"}

func migrateLegacyConfigBytes(data []byte) ([]byte, bool, error) {
	if len(data) == 0 || len(data) > maxSystemConfig {
		return nil, false, fmt.Errorf("invalid system configuration size")
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(data, &cfg); err != nil || cfg == nil {
		return nil, false, fmt.Errorf("invalid system configuration JSON")
	}
	changed, err := migrateLegacyNullNetworkLists(cfg)
	if err != nil || !changed {
		return data, false, err
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

func migrateLegacyNullNetworkLists(cfg map[string]json.RawMessage) (bool, error) {
	var version int
	if err := json.Unmarshal(cfg["schema_version"], &version); err != nil || version < 0 || version > 16 {
		return false, nil
	}
	rawNet, ok := cfg["network"]
	if !ok || len(bytes.TrimSpace(rawNet)) == 0 || string(bytes.TrimSpace(rawNet)) == "null" {
		return false, nil
	}
	var network map[string]json.RawMessage
	if err := json.Unmarshal(rawNet, &network); err != nil || network == nil {
		return false, nil
	}
	changed := false
	for _, field := range legacyNullNetworkFields {
		if raw, exists := network[field]; exists && string(bytes.TrimSpace(raw)) == "null" {
			network[field] = json.RawMessage("[]")
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	encoded, err := json.Marshal(network)
	if err != nil {
		return false, err
	}
	cfg["network"] = encoded
	return true, nil
}
