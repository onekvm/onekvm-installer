package installer

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/onekvm/onekvm-installer/internal/buildinfo"
)

// ValidateImageURL accepts only explicit HTTP(S) image endpoints. The URL is
// supplied by the user and may point at any mirror, so it is not restricted to
// GitHub like release assets are.
func ValidateImageURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("image URL must be an HTTP(S) URL without embedded credentials")
	}
	return u.String(), nil
}

func imageURLClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Hour, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 8 || req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("unsafe or excessive redirect")
		}
		return nil
	}}
}

// DownloadURL downloads and verifies a user-provided HTTP(S) image URL using
// the same temporary ownership and target-capacity checks as a release asset.
func DownloadURL(ctx context.Context, d Device, rawURL string, image *DownloadedImage, report Reporter) (err error) {
	if image == nil {
		return fmt.Errorf("missing downloaded image")
	}
	validatedURL, err := ValidateImageURL(rawURL)
	if err != nil {
		return err
	}
	if report == nil {
		report = Report
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !DirectInstall(d) {
		release, leaseErr := AcquireUserdataWriteLease("/")
		if leaseErr != nil {
			return leaseErr
		}
		defer func() {
			if rErr := release(); err == nil && rErr != nil {
				err = rErr
			}
		}()
	}
	defer func() {
		if err != nil {
			_ = image.Close()
		}
	}()
	return report("op.download", func(p Progress) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, validatedURL, nil)
		if err != nil {
			return err
		}
		request.Header.Set("User-Agent", "onekvm-installer/"+buildinfo.Version)
		request.Header.Set("Accept-Encoding", "identity")
		response, err := imageURLClient().Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("download: %s", response.Status)
		}
		// Select the profile from authenticated metadata, independent of URL.
		if err := image.receive(ctx, d, response.Body, "", response.ContentLength, "", p); err != nil {
			return err
		}
		if image.Image.Profile != d.Profile {
			selected, err := ProbeTarget("/", d, image.Image.Profile)
			if err != nil {
				return err
			}
			if selected.DataMount != d.DataMount || !DirectInstall(selected) {
				return fmt.Errorf("select the target before downloading this image")
			}
			image.device = selected
		}
		return nil
	})
}
