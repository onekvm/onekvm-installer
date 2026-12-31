package installer

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/onekvm/onekvm-installer/internal/buildinfo"
)

const (
	ChannelStable  = "stable"
	ChannelPreview = "preview"
)

type githubRelease struct {
	Release
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
}

var previewTag = regexp.MustCompile(`(?i)(^|[-._/ ])(public[-._ ]*)?preview($|[-._/ +]|[0-9])`)
var previewTitle = regexp.MustCompile(`(?i)\bpublic[-._ ]+preview\b`)

func (r githubRelease) channel() string {
	if !r.Prerelease {
		return ChannelStable
	}
	if previewTag.MatchString(r.Tag) || previewTitle.MatchString(r.Name) {
		return ChannelPreview
	}
	return "prerelease"
}

// Only the built-in repositories use discovery. An explicit tag (including
// "latest") and custom catalogs always select a single GitHub release.
func DiscoverChannels(repository, tag string) bool {
	if tag == "" {
		for _, repo := range DefaultCatalog {
			if repository == repo {
				return true
			}
		}
	}
	return false
}

func fetchSingle(ctx context.Context, base, tag string) (Release, error) {
	endpoint := base + "/latest"
	if tag != "" && tag != "latest" {
		endpoint = base + "/tags/" + url.PathEscape(tag)
	}
	var r githubRelease
	if _, err := githubJSON(ctx, endpoint, &r); err != nil {
		return Release{}, err
	}
	if r.Draft {
		return Release{}, fmt.Errorf("release %q is a draft", r.Tag)
	}
	for i := range r.Assets {
		r.Assets[i].Channel, r.Assets[i].ReleaseTag = r.channel(), r.Tag
	}
	return r.Release, nil
}

func FetchRelease(ctx context.Context, repository, tag string) (Release, error) {
	if !repoPattern.MatchString(repository) {
		return Release{}, fmt.Errorf("invalid GitHub repository")
	}
	base := "https://api.github.com/repos/" + repository + "/releases"
	if !DiscoverChannels(repository, tag) {
		return fetchSingle(ctx, base, tag)
	}

	// GitHub's designated latest release excludes prereleases. Fetch it
	// independently so a missing stable release cannot hide the first preview.
	type result struct {
		rel Release
		err error
	}
	stable := make(chan result, 1)
	go func() {
		rel, err := fetchSingle(ctx, base, "latest")
		stable <- result{rel, err}
	}()
	previews, previewErr := previewAssets(ctx, repository, base)
	s := <-stable
	if err := ctx.Err(); err != nil {
		return Release{}, err
	}
	if len(previews) == 0 && len(s.rel.Assets) == 0 {
		return Release{}, errors.Join(s.err, previewErr)
	}
	s.rel.Assets = append(s.rel.Assets, previews...)
	if s.rel.Tag == "" && len(previews) > 0 {
		s.rel.Tag = previews[0].ReleaseTag
		if s.rel.Tag == "" {
			s.rel.Tag = "Public Preview"
		}
	}
	return s.rel, nil
}

func previewAssets(ctx context.Context, repository, base string) ([]ReleaseAsset, error) {
	missing := make(map[string]bool)
	for profile, repo := range DefaultCatalog {
		if repo == repository {
			missing[profile] = true
		}
	}
	// Keep API requests bounded on small devices. Construct every page URL
	// locally so a Link header can never redirect the GitHub token.
	var releases []githubRelease
	var listErr error
	for page := 1; page <= 5; page++ {
		var batch []githubRelease
		more, err := githubJSON(ctx, fmt.Sprintf("%s?per_page=20&page=%d", base, page), &batch)
		if err != nil {
			listErr = err
			break
		}
		for _, r := range batch {
			if !r.Draft && r.Tag != "" && r.channel() == ChannelPreview {
				releases = append(releases, r)
			}
		}
		if !more {
			break
		}
	}
	slices.SortStableFunc(releases, func(a, b githubRelease) int {
		return b.PublishedAt.Compare(a.PublishedAt)
	})
	var assets []ReleaseAsset
	for _, r := range releases {
		for _, a := range r.Assets {
			profile := ReleaseProfile(a.Name)
			if !missing[profile] {
				continue
			}
			a.Channel, a.ReleaseTag = ChannelPreview, r.Tag
			assets = append(assets, a)
			delete(missing, profile)
		}
	}
	if len(missing) > 0 && buildinfo.PreviewURL != "" {
		index, err := fetchPreview(ctx, missing)
		if err != nil {
			return assets, errors.Join(listErr, err)
		}
		assets = append(assets, index.Assets...)
	}
	return assets, listErr
}
