package installer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
)

type Request struct {
	NetworkPolicy   *NetworkPolicy    `json:"network_policy,omitempty"`
	Version         int               `json:"version"`
	Token           string            `json:"token"`
	State           string            `json:"state"`
	Device          Device            `json:"device"`
	Image           Image             `json:"image"`
	ImageBytes      int64             `json:"image_bytes"`
	FileSHA256      string            `json:"file_sha256"`
	FirstbootSHA256 string            `json:"firstboot_sha256"`
	ConfigSHA256    string            `json:"config_sha256,omitempty"`
	SSHEnabled      bool              `json:"ssh_enabled,omitempty"`
	Timezone        string            `json:"timezone,omitempty"`
	KernelSHA256    string            `json:"kernel_sha256"`
	EnvSHA256       string            `json:"env_sha256"`
	BootFiles       map[string]string `json:"boot_files,omitempty"`
}
type Marker struct {
	Version       int    `json:"version"`
	Token         string `json:"token"`
	Device        Device `json:"device"`
	RequestSHA256 string `json:"request_sha256"`
}
type Reporter func(label string, operation func(Progress) error) error

func Report(label string, operation func(Progress) error) error { return operation(nil) }

func freeBytes(path string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
func StageDir(d Device) string { return filepath.Join(d.DataMount, StageName) }

func Prepare(ctx context.Context, d Device, source string, asset *ReleaseAsset, firstboot []byte, report Reporter) (req Request, err error) {
	return prepare(ctx, d, source, asset, nil, firstboot, nil, report)
}

func PrepareDownloaded(ctx context.Context, d Device, image *DownloadedImage, firstboot []byte, report Reporter) (Request, error) {
	if image == nil || !SameDisk(d, image.device) || image.Image.Profile != d.Profile {
		return Request{}, fmt.Errorf("download does not match the selected target")
	}
	return prepare(ctx, d, image.Source, nil, image, firstboot, nil, report)
}

func prepare(ctx context.Context, d Device, source string, asset *ReleaseAsset, downloaded *DownloadedImage, firstboot []byte, snapshot *SystemSnapshot, report Reporter) (req Request, err error) {
	policy, err := ParseNetworkPolicy(firstboot)
	if err != nil {
		return req, err
	}
	if snapshot != nil {
		policy = snapshot.NetworkPolicy
	}
	if err := policy.Validate(); err != nil {
		return req, err
	}
	if snapshot != nil && !d.Reinstall {
		return req, fmt.Errorf("configuration migration requires an installed OneKVM system")
	}
	if DirectInstall(d) {
		return req, fmt.Errorf("direct installation must not create a staging directory")
	}
	if report == nil {
		report = Report
	}
	if err = d.CanArm(); err != nil {
		return req, err
	}
	current, err := ProbeTarget("/", d, d.Profile)
	if err != nil {
		return req, err
	}
	if !SameDisk(d, current) {
		return req, fmt.Errorf("storage changed since detection")
	}
	releaseLease, err := AcquireUserdataWriteLease("/")
	if err != nil {
		return req, err
	}
	defer func() {
		if rErr := releaseLease(); err == nil && rErr != nil {
			err = rErr
		}
	}()
	original := source
	if downloaded == nil {
		downloaded = &DownloadedImage{}
		defer downloaded.Close()
		if asset != nil {
			err = DownloadImage(ctx, d, *asset, downloaded, report)
		} else {
			err = report("op.verify", func(p Progress) error {
				input, err := openPublisherInput(source)
				if err != nil {
					return err
				}
				defer input.Close()
				return downloaded.receive(ctx, d, input, d.Profile, -1, "", p)
			})
		}
		if err != nil {
			return req, err
		}
	}
	info := downloaded.Image
	source = downloaded.Source
	if info.PublisherFileSHA256 == "" || info.Profile != d.Profile {
		return req, fmt.Errorf("a trusted image for the selected target is required")
	}
	err = report("op.cleanup", func(Progress) error {
		localSource := original
		if asset != nil {
			localSource = ""
		}
		return ResetStaging(d, localSource)
	})
	if err != nil {
		return req, err
	}
	dir := StageDir(d)
	if e := CheckNetworkPolicy(info, policy); e != nil {
		return req, e
	}
	mem, err := Memory("MemTotal")
	if err != nil {
		return req, err
	}
	if snapshot != nil {
		if err := checkConfigVersion(snapshot.Version, info); err != nil {
			return req, err
		}
		f, err := os.Open(source)
		if err != nil {
			return req, err
		}
		free, spaceErr := FatFreeBytes(io.NewSectionReader(f, info.BootStart*512, info.BootSectors*512))
		closeErr := f.Close()
		if spaceErr != nil {
			return req, spaceErr
		}
		if closeErr != nil {
			return req, closeErr
		}
		// The hook and rewritten script growth fit comfortably in 1 MiB.
		if free < int64(len(snapshot.Data))+MiB {
			return req, fmt.Errorf("image boot partition has insufficient configuration restoration space")
		}
	}
	imageBytes := info.PayloadSize + 512 + PublisherSector
	if imageBytes+RAMReserve > mem {
		return req, fmt.Errorf("image needs %d MiB RAM plus %d MiB recovery reserve; device has %d MiB", imageBytes/MiB, RAMReserve/MiB, mem/MiB)
	}
	staged := filepath.Join(dir, "image.img")
	if err = ctx.Err(); err != nil {
		return req, err
	}
	if err = downloaded.moveTo(d, info, staged); err != nil {
		return req, err
	}
	machine, err := MachineFor(d.Profile)
	if err != nil {
		return req, err
	}
	err = report("Extracting installer recovery kernel", func(p Progress) error {
		if d.Reinstall {
			reinstall, ok := machine.(interface {
				PrepareReinstall(string, string, Request, Progress) error
			})
			if !ok {
				return fmt.Errorf("reinstallation is unavailable for %s", d.Profile)
			}
			return reinstall.PrepareReinstall(staged, dir, Request{Device: d}, p)
		}
		return machine.ExtractBootstrap(staged, dir, p)
	})
	if err != nil {
		return req, err
	}
	err = report("op.finalize", func(p Progress) error {
		if err = WritePrivate(filepath.Join(dir, "firstboot.txt"), firstboot); err != nil {
			return err
		}
		token := make([]byte, 32)
		if _, err = rand.Read(token); err != nil {
			return err
		}
		req = Request{Version: RecoveryAPI, Token: hex.EncodeToString(token), State: "prepared", Device: d, Image: info, ImageBytes: imageBytes, FileSHA256: info.PublisherFileSHA256, NetworkPolicy: policy}
		if snapshot != nil {
			data, _, _, e := systemConfiguration(snapshot.Data)
			if e != nil {
				return e
			}
			defer clear(data)
			if err = WritePrivate(filepath.Join(dir, SystemConfigName), data); err != nil {
				return err
			}
			req.ConfigSHA256, err = HashFile(filepath.Join(dir, SystemConfigName), nil)
			if err != nil {
				return err
			}
			req.SSHEnabled, req.Timezone = snapshot.SSHEnabled, snapshot.Timezone
		}
		if err = machine.PrepareBootstrap(dir, req); err != nil {
			return err
		}
		if err = RequestHashes(&req, dir, false, p); err != nil {
			return err
		}
		if err = WriteJSON(filepath.Join(dir, "request.json"), req); err != nil {
			return err
		}
		return nil
	})
	return req, err
}

func LoadPrepared(d Device, progress Progress) (Request, error) {
	return loadPrepared(d, true, progress)
}

func loadPrepared(d Device, recheckImage bool, progress Progress) (Request, error) {
	var req Request
	err := ReadJSON(filepath.Join(StageDir(d), "request.json"), &req)
	if err != nil {
		return req, err
	}
	if req.Version != RecoveryAPI || req.ImageBytes != req.Image.PayloadSize+512+PublisherSector ||
		len(req.FileSHA256) != 64 || req.FileSHA256 != req.Image.PublisherFileSHA256 ||
		len(req.Token) != 64 || !SameDisk(d, req.Device) || (req.State != "prepared" && req.State != "arming" && req.State != "armed") {
		return req, fmt.Errorf("installation request does not match this device / state")
	}
	if err := RequestHashes(&req, StageDir(d), true, progress); err != nil {
		return req, err
	}
	if recheckImage {
		info, err := Verify(filepath.Join(StageDir(d), "image.img"), d.Profile, req.ImageBytes, progress)
		if err != nil {
			return req, err
		}
		if info != req.Image {
			return req, fmt.Errorf("staged image differs from the installation request")
		}
	}
	return req, nil
}

func RequestHashes(req *Request, dir string, verify bool, progress Progress) error {
	if err := CheckNetworkPolicy(req.Image, req.NetworkPolicy); err != nil {
		return err
	}
	firstboot, err := os.ReadFile(filepath.Join(dir, "firstboot.txt"))
	if err != nil {
		return err
	}
	policy, err := ParseNetworkPolicy(firstboot)
	if err != nil {
		return err
	}
	if (req.ConfigSHA256 == "" || policy != nil) && !reflect.DeepEqual(policy, req.NetworkPolicy) {
		return fmt.Errorf("staged network policy does not match firstboot configuration")
	}
	files := []struct {
		name string
		hash *string
	}{
		{"kernel.itb", &req.KernelSHA256},
		{"firstboot.txt", &req.FirstbootSHA256}, {"uEnv.txt", &req.EnvSHA256},
	}
	machine, machineErr := MachineFor(req.Device.Profile)
	if machineErr == nil && len(machine.BootstrapFiles()) > 0 {
		names := machine.BootstrapFiles()
		if !verify {
			req.BootFiles = map[string]string{}
		} else if len(req.BootFiles) != len(names) {
			return fmt.Errorf("invalid bootstrap hash inventory")
		}
		files = []struct {
			name string
			hash *string
		}{{"firstboot.txt", &req.FirstbootSHA256}}
		for _, name := range names {
			hash, err := HashFile(filepath.Join(dir, name), nil)
			if err != nil {
				return err
			}
			if verify && req.BootFiles[name] != hash {
				return fmt.Errorf("staged %s changed", name)
			}
			req.BootFiles[name] = hash
		}
	} else if len(req.BootFiles) > 0 {
		return fmt.Errorf("unexpected bootstrap hash inventory")
	}

	if req.ConfigSHA256 != "" {
		files = append(files, struct {
			name string
			hash *string
		}{SystemConfigName, &req.ConfigSHA256})
	}
	var total, offset int64
	for _, file := range files {
		s, err := os.Stat(filepath.Join(dir, file.name))
		if err != nil {
			return err
		}
		total += s.Size()
	}
	if progress != nil {
		progress(0, total)
	}
	for _, file := range files {
		hash, err := HashFile(filepath.Join(dir, file.name), func(done, _ int64) {
			if progress != nil {
				progress(offset+done, total)
			}
		})
		if err != nil {
			return err
		}
		if verify && hash != *file.hash {
			return fmt.Errorf("staged %s changed", file.name)
		}
		*file.hash = hash
		s, err := os.Stat(filepath.Join(dir, file.name))
		if err != nil {
			return err
		}
		offset += s.Size()
	}
	return nil
}

// Arm validates everything before replacing the stock boot files. Once cleanup
// starts, userdata must be retained and only finishing this installation is
// supported: the old boot files are deliberately not backed up.
func Arm(d Device, report Reporter) (access AccessInfo, err error) {
	if err := d.CanArm(); err != nil {
		return AccessInfo{}, err
	}
	if report == nil {
		report = Report
	}
	releaseLease, leaseErr := AcquireUserdataWriteLease("/")
	if leaseErr != nil {
		return AccessInfo{}, leaseErr
	}
	defer func() {
		if rErr := releaseLease(); err == nil && rErr != nil {
			err = rErr
		}
	}()
	var req Request
	err = report("Rechecking staged image and configuration", func(p Progress) error {
		var e error
		req, e = LoadPrepared(d, p)
		return e
	})
	if err != nil {
		return AccessInfo{}, err
	}
	if req.State == "armed" {
		return AccessInfo{}, fmt.Errorf("installation already armed; reboot to install")
	}
	access, err = preparedRequestAccess(StageDir(d), req)
	if err != nil {
		return AccessInfo{}, err
	}
	mem, err := Memory("MemTotal")
	if err != nil {
		return AccessInfo{}, err
	}
	if req.ImageBytes+RAMReserve > mem {
		return AccessInfo{}, fmt.Errorf("insufficient recovery RAM")
	}
	current, err := ProbeTarget("/", d, d.Profile)
	if err != nil {
		return AccessInfo{}, err
	}
	if !SameDisk(d, current) {
		return AccessInfo{}, fmt.Errorf("boot medium changed")
	}
	machine, err := MachineFor(d.Profile)
	if err != nil {
		return AccessInfo{}, err
	}
	if err := machine.ActivateRecovery(d, req, report); err != nil {
		return AccessInfo{}, err
	}
	return access, nil
}

func PrepareWithConfig(ctx context.Context, d Device, source string, asset *ReleaseAsset, snapshot SystemSnapshot, report Reporter) (Request, error) {
	return prepare(ctx, d, source, asset, nil, nil, &snapshot, report)
}
func PrepareDownloadedWithConfig(ctx context.Context, d Device, image *DownloadedImage, snapshot SystemSnapshot, report Reporter) (Request, error) {
	if image == nil || !SameDisk(d, image.device) || image.Image.Profile != d.Profile {
		return Request{}, fmt.Errorf("download does not match the selected target")
	}
	return prepare(ctx, d, image.Source, nil, image, nil, &snapshot, report)
}
func preparedRequestAccess(dir string, req Request) (AccessInfo, error) {
	if req.ConfigSHA256 == "" {
		return preparedAccess(dir, req.FirstbootSHA256)
	}
	data, err := loadSystemConfig(dir, req.ConfigSHA256)
	if err != nil {
		return AccessInfo{}, err
	}
	defer clear(data)
	sanitized, access, _, err := systemConfiguration(data)
	clear(sanitized)
	return access, err
}
