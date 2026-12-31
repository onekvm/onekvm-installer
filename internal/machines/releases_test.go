package machines_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/onekvm/onekvm-installer/internal/installer"
)

const releasePath = "/repos/onekvm/onekvm-release-nanokvm/releases"

func githubFixture(t *testing.T, index string, routes map[string]string) *atomic.Int32 {
	t.Helper()
	previewFixture(t, &index)
	t.Setenv("GITHUB_TOKEN", "test-token")
	preview := http.DefaultTransport
	indexCalls := new(atomic.Int32)
	http.DefaultTransport = previewTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" {
			indexCalls.Add(1)
			return preview.RoundTrip(r)
		}
		if r.URL.Scheme != "https" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("unexpected GitHub request", r.URL)
		}
		body, ok := routes[r.URL.RequestURI()]
		if !ok {
			t.Errorf("unexpected discovery request %s", r.URL)
		}
		if body == "" {
			return &http.Response{StatusCode: 404, Status: "404 Not Found", Body: http.NoBody}, nil
		}
		header := make(http.Header)
		if _, ok := routes[releasePath+"?per_page=20&page=2"]; ok && r.URL.Query().Get("page") == "1" {
			header.Set("Link", `<https://other.example.org/>; rel="next"`)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
	})
	return indexCalls
}

func TestDiscoverPublishedPreviewsAndStable(t *testing.T) {
	if len(installer.Machines()) != 3 {
		t.Skip("requires all test machines")
	}
	// A stale entry for a profile already on GitHub must not block the eMMC fallback.
	index := fmt.Sprintf(`{"nanokvm":%s,"pro-sd":{},"pro-emmc":%s}`, previewEntry("onekvm-nanokvm-older.img"), previewEntry("onekvm-nanokvm-pro-emmc-index.img"))
	calls := githubFixture(t, index, map[string]string{
		releasePath + "/latest": `{"tag_name":"v1","assets":[{"name":"onekvm-nanokvm-stable.img"}]}`,
		releasePath + "?per_page=20&page=1": `[
			{"tag_name":"public-preview-r9","draft":true,"prerelease":true,"published_at":"2026-12-10T00:00:00Z","assets":[{"name":"onekvm-nanokvm-draft.img"}]},
			{"tag_name":"v3-rc","prerelease":true,"published_at":"2026-12-09T00:00:00Z","assets":[{"name":"onekvm-nanokvm-rc.img"}]},
			{"tag_name":"v2-preview-r1","prerelease":true,"published_at":"2026-12-01T00:00:00Z","assets":[{"name":"onekvm-nanokvm-old.img"}]},
			{"tag_name":"v2","name":"Public Preview 2","prerelease":true,"published_at":"2026-12-02T00:00:00Z","assets":[{"name":"onekvm-nanokvm-pro-sd-test.img.xz"}]}
		]`,
		releasePath + "?per_page=20&page=2": `[
			{"tag_name":"v2.0.0-preview-r2","prerelease":true,"published_at":"2026-12-03T00:00:00Z","assets":[{"name":"onekvm-nanokvm-test.img.gz","browser_download_url":"https://github.com/org/repo/releases/download/test/onekvm-nanokvm-test.img.gz"}]},
			{"tag_name":"v3-public-preview","prerelease":true,"published_at":"2026-12-05T00:00:00Z","assets":[{"name":"onekvm-nanokvm-test.fwup"}]}
		]`,
	})
	rel, err := installer.FetchRelease(context.Background(), installer.DefaultCatalog["nanokvm"], "")
	if err != nil || calls.Load() != 1 {
		t.Fatal(rel, calls.Load(), err)
	}
	sg := installer.ImageAssets(rel, "nanokvm")
	if len(sg) != 2 || sg[0].Channel != "stable" || sg[0].ReleaseTag != "v1" ||
		sg[1].Channel != "preview" || sg[1].ReleaseTag != "v2.0.0-preview-r2" || sg[1].Name != "onekvm-nanokvm-test.img.gz" {
		t.Fatal("expected stable and the most recently published preview", sg)
	}
	sd, emmc := installer.ImageAssets(rel, "pro-sd"), installer.ImageAssets(rel, "pro-emmc")
	if len(sd) != 1 || sd[0].ReleaseTag != "v2" || sd[0].Channel != "preview" ||
		len(emmc) != 1 || emmc[0].Channel != "preview" || emmc[0].Name != "onekvm-nanokvm-pro-emmc-index.img" {
		t.Fatal("missing per-medium fallback", sd, emmc)
	}
}

func TestDiscoverPreviewWithoutStableOrIndex(t *testing.T) {
	if len(installer.Machines()) == 0 {
		t.Skip("requires a supported machine")
	}
	calls := githubFixture(t, "invalid index", map[string]string{
		releasePath + "/latest": "",
		releasePath + "?per_page=20&page=1": `[{"tag_name":"preview-r1","prerelease":true,"assets":[
			{"name":"onekvm-nanokvm-test.img"},{"name":"onekvm-nanokvm-pro-sd-test.img"},{"name":"onekvm-nanokvm-pro-emmc-test.img"}
		]}]`,
	})
	rel, err := installer.FetchRelease(context.Background(), "onekvm/onekvm-release-nanokvm", "")
	if err != nil || calls.Load() != 0 || len(rel.Assets) != len(installer.Machines()) || rel.Tag != "preview-r1" {
		t.Fatal("incomplete preview discovery", rel, calls.Load(), err)
	}
}

func TestStableSurvivesUnavailablePreviewSources(t *testing.T) {
	if len(installer.Machines()) == 0 {
		t.Skip("requires a supported machine")
	}
	githubFixture(t, "invalid index", map[string]string{
		releasePath + "/latest":             `{"tag_name":"stable-1","assets":[{"name":"onekvm-nanokvm-test.img"}]}`,
		releasePath + "?per_page=20&page=1": "",
	})
	rel, err := installer.FetchRelease(context.Background(), "onekvm/onekvm-release-nanokvm", "")
	if err != nil || len(rel.Assets) != 1 || rel.Assets[0].Channel != "stable" {
		t.Fatal(rel, err)
	}
}

func TestExplicitReleaseDoesNotMixChannels(t *testing.T) {
	for _, tag := range []string{"latest", "preview-r1"} {
		t.Run(tag, func(t *testing.T) {
			suffix := "/latest"
			if tag != "latest" {
				suffix = "/tags/" + tag
			}
			calls := githubFixture(t, "invalid index", map[string]string{
				releasePath + suffix: `{"tag_name":"pinned","assets":[{"name":"onekvm-nanokvm-test.img"}]}`,
			})
			rel, err := installer.FetchRelease(context.Background(), "onekvm/onekvm-release-nanokvm", tag)
			if err != nil || calls.Load() != 0 || rel.Tag != "pinned" || len(rel.Assets) != 1 {
				t.Fatal(rel, calls.Load(), err)
			}
		})
	}
}
