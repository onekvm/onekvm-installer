package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/onekvm/onekvm-installer/internal/installer"
)

func TestUpgradeFlowFromReinstallMenuAndCommand(t *testing.T) {
	for _, cmd := range []string{"install", "upgrade"} {
		t.Run(cmd, func(t *testing.T) {
			m := testModel(t)
			m.opts.Command = cmd
			m.opts.Device.Reinstall = true
			m.source = "/data/onekvm-0.2.0.img"
			m.image = installer.Image{Profile: "nanokvm", Machine: "onekvm-nanokvm", BuildID: "0.2.0-onekvm-nanokvm-r50"}
			m.deps.probeSlots = func(string, installer.Device) (installer.SlotState, error) {
				return installer.SlotState{
					CurrentSlot:    "A",
					TargetSlot:     "B",
					CurrentDevice:  "/dev/mmcblk0p2",
					TargetDevice:   "/dev/mmcblk0p3",
					TargetSectors:  installer.MinRootSlotSectors,
					CurrentVersion: "0.1.0",
					CurrentBuild:   "0.1.0-onekvm-nanokvm-r1",
				}, nil
			}
			var upgraded bool
			m.deps.upgrade = func(_ context.Context, d installer.Device, source string, _ *installer.ReleaseAsset, _ *installer.NetworkPolicy, _ installer.Reporter) (installer.UpgradeResult, error) {
				upgraded = true
				if !d.Reinstall || source != "/data/onekvm-0.2.0.img" {
					t.Fatalf("unexpected upgrade input: %+v %q", d, source)
				}
				return installer.UpgradeResult{
					FromSlot:     "A",
					ToSlot:       "B",
					TargetDevice: "/dev/mmcblk0p3",
					BuildID:      "0.2.0-onekvm-nanokvm-r50",
					Permissions:  installer.PermissionFixReport{AppDataFixed: 3, OpkgFixed: true, ConfigMigrated: true},
					Access:       installer.AccessInfo{Username: "admin", Network: installer.Network{Mode: "static", Address: "10.0.0.7/24"}},
				}, nil
			}

			m.checkNext = "account"
			runJobs(m, m.afterChecks())
			if cmd == "install" {
				if m.page != reinstallModePage {
					t.Fatalf("expected reinstallModePage, got %v", m.page)
				}
				// First item is upgrade.
				runJobs(m, m.selectItem())
			}
			if m.page != upgradeReviewPage {
				t.Fatalf("expected upgradeReviewPage, got %v (err=%s)", m.page, m.errKey)
			}
			review := ansi.Strip(m.View())
			if !strings.Contains(review, "A -> B") || !strings.Contains(review, "/dev/mmcblk0p3") {
				t.Fatalf("upgrade review missing slot transition:\n%s", review)
			}

			runJobs(m, m.selectItem())
			if !upgraded || m.page != rebootPage || m.message != "done.upgrade" {
				t.Fatalf("upgrade did not reach rebootPage: upgraded=%v page=%v msg=%q", upgraded, m.page, m.message)
			}
			doneView := ansi.Strip(m.View())
			if !strings.Contains(doneView, "0.2.0-onekvm-nanokvm-r50") || !strings.Contains(doneView, "5") {
				t.Fatalf("reboot view missing build or repaired permission count:\n%s", doneView)
			}
			finalMsg := m.finalMessage()
			if !strings.Contains(finalMsg, "https://10.0.0.7/") {
				t.Fatalf("final message missing preserved access URL:\n%s", finalMsg)
			}
		})
	}
}

func TestUpgradeRejectsDowngrade(t *testing.T) {
	m := testModel(t)
	m.opts.Command = "upgrade"
	m.opts.Device.Reinstall = true
	m.source = "/data/onekvm-0.1.0.img"
	m.image = installer.Image{Profile: "nanokvm", BuildID: "0.1.0-onekvm-nanokvm-r1"}
	m.deps.probeSlots = func(string, installer.Device) (installer.SlotState, error) {
		return installer.SlotState{CurrentSlot: "A", TargetSlot: "B", CurrentVersion: "0.2.0"}, nil
	}
	m.checkNext = "account"
	runJobs(m, m.afterChecks())
	if m.page == upgradeReviewPage || m.errKey == "" {
		t.Fatalf("downgrade was not rejected: page=%v errKey=%q", m.page, m.errKey)
	}
}
