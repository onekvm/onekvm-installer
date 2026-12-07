package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// DownloadedImage owns one wizard session's verified download. Recovery images
// live on userdata until PrepareDownloaded moves them into the final request;
// direct SD images live in RAM and never create a recovery staging directory.
type DownloadedImage struct {
	Source string
	Image  Image
	device Device
	mu     sync.Mutex
	dir    string
	closed bool
}

// Close can also cancel ownership before a worker has created its directory.
// This lets Ctrl+C remove incomplete downloads without waiting for network I/O.
func (image *DownloadedImage) Close() error {
	image.mu.Lock()
	image.closed = true
	dir := image.dir
	image.mu.Unlock()
	if dir == "" {
		return nil
	}
	var release func() error
	if filepath.Dir(dir) != "/run" {
		if r, err := AcquireUserdataWriteLease("/"); err == nil {
			release = r
		}
	}
	err := os.RemoveAll(dir)
	if release != nil {
		if rErr := release(); err == nil && rErr != nil {
			err = rErr
		}
	}
	if err == nil {
		image.mu.Lock()
		if image.dir == dir {
			image.dir = ""
		}
		image.mu.Unlock()
	}
	return err
}

func (image *DownloadedImage) create(parent string, d Device) error {
	image.mu.Lock()
	defer image.mu.Unlock()
	if image.closed {
		return context.Canceled
	}
	if image.dir != "" {
		return fmt.Errorf("download already started")
	}
	dir, err := os.MkdirTemp(parent, ".onekvm-download-")
	if err != nil {
		return err
	}
	image.dir, image.Source, image.device = dir, filepath.Join(dir, "image.img"), d
	return nil
}

func (image *DownloadedImage) moveTo(d Device, verified Image, destination string) error {
	image.mu.Lock()
	defer image.mu.Unlock()
	if image.closed {
		return context.Canceled
	}
	if !SameDisk(d, image.device) || verified != image.Image {
		return fmt.Errorf("download does not match the verified target and image")
	}
	if err := os.Rename(image.Source, destination); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(destination))
}

func DownloadImage(ctx context.Context, d Device, asset ReleaseAsset, image *DownloadedImage, report Reporter) (err error) {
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
	if report == nil {
		report = Report
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return report("op.download", func(p Progress) error {
		body, err := OpenReleaseStream(ctx, asset)
		if err != nil {
			return err
		}
		defer body.Close()
		return image.receive(ctx, d, body, d.Profile, asset.Size, asset.Digest, p)
	})
}

func stageCapacity(d Device) (string, int64, error) {
	parent, reserve, memoryField := d.DataMount, int64(256*MiB), "MemTotal"
	if DirectInstall(d) {
		parent, reserve, memoryField = "/run", RAMReserve, "MemAvailable"
	}
	memory, err := Memory(memoryField)
	if err != nil {
		return "", 0, err
	}
	free, err := freeBytes(parent)
	if err != nil {
		return "", 0, err
	}
	limit := min(d.Bytes, 4*1024*MiB, free-reserve, memory-RAMReserve)
	if limit <= 2*PublisherSector {
		return "", 0, fmt.Errorf("insufficient space to verify the complete image before writing")
	}
	return parent, limit, nil
}

func (image *DownloadedImage) receive(ctx context.Context, d Device, input io.Reader, expected string, wireSize int64, digest string, p Progress) error {
	parent, limit, err := stageCapacity(d)
	if err != nil {
		return err
	}
	wireLimit := min(d.Bytes, 4*1024*MiB) + MiB
	if wireSize > wireLimit {
		return fmt.Errorf("image exceeds transfer capacity")
	}
	if err := image.create(parent, d); err != nil {
		return err
	}
	h := sha256.New()
	if wireSize >= 0 {
		wireLimit = wireSize
	}
	bounded := &io.LimitedReader{R: input, N: wireLimit + 1}
	var wire io.Reader = bounded
	if digest != "" {
		wire = io.TeeReader(wire, h)
	}
	stream := WithProgress(wire, max(wireSize, 0), p)
	info, err := stagePublisherImage(ctx, stream, image.Source, expected, limit, nil)
	if err != nil {
		return err
	}
	if bounded.N == 0 || wireSize >= 0 && bounded.N != 1 {
		return fmt.Errorf("incomplete or oversized image transfer")
	}
	if digest != "" && digest != "sha256:"+hex.EncodeToString(h.Sum(nil)) {
		return fmt.Errorf("GitHub asset SHA-256 mismatch")
	}
	image.Image = info
	return ctx.Err()
}

// OpenVerifiedDirect stages local images once and uses an existing verified
// download in place. Only the private verified copy is handed to the writer.
func OpenVerifiedDirect(ctx context.Context, d Device, source string, asset *ReleaseAsset, downloaded *DownloadedImage, p Progress) (*os.File, Image, error) {
	if downloaded == nil {
		downloaded = &DownloadedImage{}
		defer downloaded.Close()
		if asset != nil {
			err := DownloadImage(ctx, d, *asset, downloaded, func(_ string, operation func(Progress) error) error {
				return operation(p)
			})
			if err != nil {
				return nil, Image{}, err
			}
		} else {
			input, err := openPublisherInput(source)
			if err != nil {
				return nil, Image{}, err
			}
			defer input.Close()
			if err := downloaded.receive(ctx, d, input, d.Profile, -1, "", p); err != nil {
				return nil, Image{}, err
			}
		}
	}
	downloaded.mu.Lock()
	defer downloaded.mu.Unlock()
	info := downloaded.Image
	if downloaded.closed || !SameDisk(d, downloaded.device) || info.Profile != d.Profile || info.PublisherFileSHA256 == "" {
		return nil, Image{}, fmt.Errorf("download does not match the selected target and trusted image")
	}
	if DirectInstall(d) && filepath.Dir(downloaded.dir) != "/run" {
		file, copied, err := OpenImageSnapshot(ctx, downloaded.Source, d.Profile, min(d.Bytes, 4*1024*MiB), p)
		if err != nil {
			return nil, Image{}, err
		}
		if copied != info {
			file.Close()
			return nil, Image{}, fmt.Errorf("download changed since validation")
		}
		return file, info, nil
	}
	file, err := os.Open(downloaded.Source)
	return file, info, err
}
