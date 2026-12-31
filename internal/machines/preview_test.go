package machines_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onekvm/onekvm-installer/internal/buildinfo"
	"github.com/onekvm/onekvm-installer/internal/installer"
	_ "github.com/onekvm/onekvm-installer/internal/machines"
)

const previewBase = "https://images.example.org/preview"

type previewTransport func(*http.Request) (*http.Response, error)

func (f previewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func previewFixture(t *testing.T, index *string) {
	t.Helper()
	oldURL, oldTransport := buildinfo.PreviewURL, http.DefaultTransport
	t.Cleanup(func() { buildinfo.PreviewURL, http.DefaultTransport = oldURL, oldTransport })
	buildinfo.PreviewURL = previewBase
	http.DefaultTransport = previewTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody}, nil
		}
		if r.Header.Get("Authorization") != "" {
			t.Fatal("sent GitHub token to preview host")
		}
		body := "image"
		if r.URL.String() == previewBase+"/latest.json" {
			body = *index
		} else if !strings.HasPrefix(r.URL.String(), previewBase+"/images/") {
			t.Fatal("unexpected request", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

func previewEntry(name string) string {
	return fmt.Sprintf(`{"url":"%s/images/%s","size":5,"sha256":"%064x"}`, previewBase, name, 10)
}

func TestPreviewUpdatesPerTarget(t *testing.T) {
	var index string
	previewFixture(t, &index)
	t.Setenv("GITHUB_TOKEN", "test")
	catalog, err := installer.LoadCatalog("")
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{"first", "second"} {
		name := "onekvm-nanokvm-" + rev + ".img"
		index = fmt.Sprintf(`{"nanokvm":%s,"pro-sd":%s,"pro-emmc":%s}`,
			previewEntry(name), previewEntry("onekvm-nanokvm-pro-sd-a.img.xz"), previewEntry("onekvm-nanokvm-pro-emmc-b.img"))
		for profile, repo := range catalog {
			if repo != installer.DefaultCatalog[profile] {
				t.Fatalf("unexpected %s source %q", profile, repo)
			}
			rel, err := installer.FetchRelease(context.Background(), repo, "")
			if err != nil {
				t.Fatal(err)
			}
			assets := installer.ImageAssets(rel, profile)
			if len(assets) != 1 || assets[0].Size != 5 || assets[0].Digest != fmt.Sprintf("sha256:%064x", 10) {
				t.Fatal(profile, assets)
			}
			want := 2
			if profile == "nanokvm" {
				want = 1
				if assets[0].Name != name {
					t.Fatal("stale preview", assets)
				}
			}
			if len(installer.CandidateImages(rel, profile)) != want {
				t.Fatal("wrong device family", profile, rel)
			}
			body, err := installer.OpenReleaseStream(context.Background(), assets[0])
			if err != nil {
				t.Fatal(err)
			}
			body.Close()
		}
	}
}

func TestPreviewRejectsUnexpectedAssets(t *testing.T) {
	if _, err := installer.MachineFor("nanokvm"); err != nil {
		t.Skip("NanoKVM unavailable")
	}
	var index string
	previewFixture(t, &index)
	entry := previewEntry("onekvm-nanokvm-test.img")
	for _, bad := range []string{
		strings.Replace(entry, "https:", "http:", 1),
		strings.Replace(entry, "images.example.org", "other.example.org", 1),
		strings.Replace(entry, "https://", "https://user@", 1),
		strings.Replace(entry, `"size":5`, `"size":0`, 1),
		strings.Replace(entry, "0000", "xyz", 1),
		previewEntry("onekvm-nanokvm-pro-sd-x.img"),
		previewEntry("onekvm-nanokvm-go-sd-x.img"),
		previewEntry("onekvm-nanokvm.zip"),
	} {
		index = `{"nanokvm":` + bad + "}"
		if _, err := installer.FetchRelease(context.Background(), installer.DefaultCatalog["nanokvm"], ""); err == nil || !strings.Contains(err.Error(), "public preview") {
			t.Fatal("invalid entry accepted", bad)
		}
	}
	index = "{}"
	rel, _ := installer.FetchRelease(context.Background(), installer.DefaultCatalog["nanokvm"], "")
	if len(rel.Assets) != 0 {
		t.Fatal("missing images must not fall back to another source", rel)
	}
	// A GitHub asset cannot opt into the preview download origin.
	if _, err := installer.OpenReleaseStream(context.Background(), installer.ReleaseAsset{URL: previewBase + "/images/other.img"}); err == nil {
		t.Fatal("ordinary release accepted preview host")
	}
}

func TestExplicitGitHubSourcesOverridePreview(t *testing.T) {
	previewFixture(t, new(string))
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(`{"nanokvm":"owner/images"}`), 0600); err != nil {
		t.Fatal(err)
	}
	custom, err := installer.LoadCatalog(path)
	if err != nil || custom["nanokvm"] != "owner/images" {
		t.Fatal(custom, err)
	}
	tagged, err := installer.LoadCatalog("")
	if err != nil {
		t.Fatal(err)
	}
	for profile, repo := range tagged {
		if repo != installer.DefaultCatalog[profile] || installer.DiscoverChannels(repo, "v1") {
			t.Fatal("explicit GitHub tag ignored", profile, repo)
		}
	}
}
