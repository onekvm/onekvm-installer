package installer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/onekvm/onekvm-installer/internal/buildinfo"
)

type previewImage struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func fetchPreview(ctx context.Context, missing map[string]bool) (Release, error) {
	var rel Release
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildinfo.PreviewURL+"/latest.json", nil)
	if err != nil {
		return rel, err
	}
	if !previewOrigin(req.URL) || req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return rel, fmt.Errorf("invalid public preview index URL")
	}
	req.Header.Set("User-Agent", "onekvm-installer/"+buildinfo.Version)
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := httpClient(30 * time.Second).Do(req)
	if err != nil {
		return rel, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return rel, fmt.Errorf("public preview: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MiB+1))
	if err != nil {
		return rel, err
	}
	if len(data) > MiB {
		return rel, fmt.Errorf("public preview index exceeds 1 MiB")
	}
	var index map[string]previewImage
	if err := json.Unmarshal(data, &index); err != nil {
		return rel, fmt.Errorf("public preview index: %w", err)
	}

	// Each profile can advance independently. Only the machines compiled
	// into this binary may supply choices to the existing target selector.
	rel.Tag = "Public Preview"
	for _, machine := range Machines() {
		entry, ok := index[machine.Profile()]
		if !ok || !missing[machine.Profile()] {
			continue
		}
		u, err := url.Parse(entry.URL)
		hash, hashErr := hex.DecodeString(entry.SHA256)
		if err != nil || !previewOrigin(u) || entry.Size <= 0 || hashErr != nil || len(hash) != 32 {
			return Release{}, fmt.Errorf("invalid public preview entry for %s", machine.Profile())
		}
		name := path.Base(u.Path)
		if !strings.HasSuffix(ImageAssetName(name), ".img") || ReleaseProfile(name) != machine.Profile() {
			return Release{}, fmt.Errorf("public preview image does not match %s", machine.Profile())
		}
		rel.Assets = append(rel.Assets, ReleaseAsset{
			Name: name, URL: entry.URL, Size: entry.Size, Digest: "sha256:" + strings.ToLower(entry.SHA256),
			Channel: ChannelPreview, fromIndex: true,
		})
	}
	return rel, nil
}

func previewOrigin(u *url.URL) bool {
	base, err := url.Parse(buildinfo.PreviewURL)
	return err == nil && base.Scheme == "https" && u.Scheme == "https" && u.Host != "" && u.Host == base.Host && u.User == nil
}
