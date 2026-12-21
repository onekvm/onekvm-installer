package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var trailerMagic = []byte("ONEKVM-IMG-META\x00")

type Image struct {
	NetworkPolicy       bool   `json:"network_policy,omitempty"`
	Profile             string `json:"profile"`
	Media               string `json:"media"`
	Machine             string `json:"machine"`
	BuildID             string `json:"build_id"`
	PayloadSize         int64  `json:"payload_size"`
	PayloadSHA256       string `json:"payload_sha256"`
	ImageSHA256         string `json:"image_sha256"`
	PublisherFileSHA256 string `json:"publisher_file_sha256,omitempty"`
	BootStart           int64  `json:"boot_start"`
	BootSectors         int64  `json:"boot_sectors"`
	RootStart           int64  `json:"root_start,omitempty"`
	RootSectors         int64  `json:"root_sectors,omitempty"`
	RootBytes           int64  `json:"root_bytes,omitempty"`
	RootFSType          string `json:"root_fstype,omitempty"`
}

type imageStream struct {
	io.Reader
	close func() error
}

func (s *imageStream) Close() error { return s.close() }

// Release images are raw .img files. Their bytes, including the metadata
// trailer, are retained unchanged through staging and the RAM copy.
func OpenImage(path string) (io.ReadCloser, error) {
	return openImage(path, nil)
}

// Progress measures actual file bytes without trusting an unverified trailer.
func openImage(path string, progress Progress) (io.ReadCloser, error) {
	if !strings.EqualFold(filepath.Ext(path), ".img") {
		return nil, fmt.Errorf("only raw .img images are supported")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	s, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !s.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("image must be a regular .img file")
	}
	if progress != nil {
		progress(0, s.Size())
	}
	r := &progressReader{Reader: f, total: s.Size(), progress: progress}
	return &imageStream{r, f.Close}, nil
}

type progressReader struct {
	io.Reader
	done, total int64
	progress    Progress
}

func (r *progressReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	r.done += int64(n)
	if r.progress != nil && n > 0 {
		r.progress(r.done, r.total)
	}
	return n, err
}

func fixedASCII(raw []byte) (string, error) {
	n := bytes.IndexByte(raw, 0)
	if n < 1 || !allZero(raw[n:]) {
		return "", fmt.Errorf("invalid metadata string padding")
	}
	for _, c := range raw[:n] {
		if c < 32 || c > 126 {
			return "", fmt.Errorf("invalid metadata string")
		}
	}
	return string(raw[:n]), nil
}
func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func parseMetadata(t []byte, size int64) (Image, error) {
	var info Image
	if len(t) != 512 || !bytes.Equal(t[:16], trailerMagic) {
		return info, fmt.Errorf("missing OneKVM metadata; legacy/vendor images are rejected")
	}
	u16 := func(i int) uint16 { return binary.LittleEndian.Uint16(t[i:]) }
	if (u16(16) != 1 && u16(16) != 2) || u16(18) != 480 || u16(22)&^uint16(1) != 0 || u16(32) != 96 || u16(34) != 0 || u16(166) != 0 || !allZero(t[232:480]) {
		return info, fmt.Errorf("unsupported metadata version, lengths or flags")
	}
	info.NetworkPolicy = u16(22)&1 != 0
	profiles := map[byte]string{1: "nanokvm", 2: "pro-sd", 3: "pro-emmc"}
	info.Profile = profiles[t[20]]
	media := byte(1)
	info.Media = "SD"
	info.Machine = "onekvm-nanokvm"
	if info.Profile == "pro-emmc" {
		media = 2
		info.Media = "MMC"
	}
	if info.Profile == "pro-emmc" || info.Profile == "pro-sd" {
		info.Machine = "onekvm-nanokvm-pro"
	}
	if info.Profile == "" || t[21] != media {
		return info, fmt.Errorf("invalid image profile/media")
	}
	machine, err := fixedASCII(t[168:232])
	if err != nil {
		return info, err
	}
	if machine != info.Machine || int(u16(164)) != len(machine) {
		return info, fmt.Errorf("invalid image machine")
	}
	info.BuildID, err = fixedASCII(t[68:164])
	if err != nil {
		return info, err
	}
	payload := binary.LittleEndian.Uint64(t[24:32])
	if payload == 0 || payload%512 != 0 || payload > uint64(size) || payload+512 != uint64(size) {
		return info, fmt.Errorf("truncated image or invalid payload length")
	}
	info.PayloadSize = int64(payload)
	info.PayloadSHA256 = hex.EncodeToString(t[36:68])
	info.ImageSHA256 = hex.EncodeToString(t[480:])
	return info, nil
}

// Verify retains only a chunk and the trailer; it checks the exact bytes that
// will be written and the legacy final hash (all bytes except its own 32 bytes).
func Verify(path, expected string, maxBytes int64, progress Progress) (Image, error) {
	return VerifyContext(context.Background(), path, expected, maxBytes, progress)
}

// VerifyContext keeps hashing interruptible while a wizard download is checked.
func VerifyContext(ctx context.Context, path, expected string, maxBytes int64, progress Progress) (Image, error) {
	var zero Image
	r, err := openPublisherInput(path)
	if err != nil {
		return zero, err
	}
	defer r.Close()
	size, err := r.Stat()
	if err != nil {
		return zero, err
	}
	return readPublisherImage(ctx, WithProgress(r, size.Size(), progress), nil, expected, maxBytes, nil)
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// ReadImageMetadata selects a target before installation; Verify still checks
// every byte before a local image can be written.
func ReadImageMetadata(path string) (Image, error) {
	if !strings.EqualFold(filepath.Ext(path), ".img") {
		return Image{}, fmt.Errorf("only raw .img images are supported")
	}
	f, err := os.Open(path)
	if err != nil {
		return Image{}, err
	}
	defer f.Close()
	s, err := f.Stat()
	if err != nil {
		return Image{}, err
	}
	if !s.Mode().IsRegular() || s.Size() < 512 {
		return Image{}, fmt.Errorf("invalid image file")
	}
	tail := make([]byte, 512)
	if _, err = f.ReadAt(tail, s.Size()-512); err != nil {
		return Image{}, err
	}
	return parseMetadata(tail, s.Size())
}

func VerifyStream(r io.Reader, expected string, maxBytes int64) (Image, error) {
	return verifyImageStream(r, expected, maxBytes, nil)
}

func verifyImageStream(r io.Reader, expected string, maxBytes int64, trust []byte) (Image, error) {
	var zero Image
	if maxBytes <= 0 {
		maxBytes = 4 * 1024 * MiB
	}
	h := sha256.New()
	keep := 512
	if trust != nil {
		keep += PublisherSector
	}
	buffer := make([]byte, MiB+keep)
	tailSize := 0
	var total int64
	var header []byte
	// Capture the root image header (SquashFS or EROFS) during the same
	// checksum scan.
	var rootHeader []byte
	var rootOffset int64
	var rootBytes int
	const (
		proLegacyPrefix     = int64(22806528)
		proLegacyRootOffset = int64(568832) * 512
		proModernPrefix     = int64(40960) * 512
		proModernRootOffset = int64(303104) * 512
	)
	proLegacyRootHeader := make([]byte, rootHeaderSize)
	var proLegacyRootBytes int
	proModernRootHeader := make([]byte, rootHeaderSize)
	var proModernRootBytes int
	legacyPrefixZero, modernPrefixZero := true, true
	for {
		buf := buffer[tailSize:]
		n, readErr := io.ReadFull(r, buf)
		if n > 0 {
			if total == 0 && n >= 512 {
				header = bytes.Clone(buf[:512])
				rootOffset = int64(binary.LittleEndian.Uint32(header[470:474])) * 512
			}
			if rootOffset > 0 && total < rootOffset+rootHeaderSize && total+int64(n) > rootOffset {
				if rootHeader == nil {
					rootHeader = make([]byte, rootHeaderSize)
				}
				start, end := max(total, rootOffset), min(total+int64(n), rootOffset+rootHeaderSize)
				rootBytes += copy(rootHeader[start-rootOffset:end-rootOffset], buf[start-total:end-total])
			}
			if total < proLegacyRootOffset+rootHeaderSize && total+int64(n) > proLegacyRootOffset {
				start, end := max(total, proLegacyRootOffset), min(total+int64(n), proLegacyRootOffset+rootHeaderSize)
				proLegacyRootBytes += copy(proLegacyRootHeader[start-proLegacyRootOffset:end-proLegacyRootOffset], buf[start-total:end-total])
			}
			if total < proModernRootOffset+rootHeaderSize && total+int64(n) > proModernRootOffset {
				start, end := max(total, proModernRootOffset), min(total+int64(n), proModernRootOffset+rootHeaderSize)
				proModernRootBytes += copy(proModernRootHeader[start-proModernRootOffset:end-proModernRootOffset], buf[start-total:end-total])
			}
			if total < proLegacyPrefix {
				legacyPrefixZero = legacyPrefixZero && allZero(buf[:min(int64(n), proLegacyPrefix-total)])
			}
			if total < proModernPrefix {
				modernPrefixZero = modernPrefixZero && allZero(buf[:min(int64(n), proModernPrefix-total)])
			}
			total += int64(n)
			if total > maxBytes {
				return zero, fmt.Errorf("image exceeds target capacity")
			}
			combined := buffer[:tailSize+n]
			if len(combined) > keep {
				h.Write(combined[:len(combined)-keep])
			}
			tailSize = copy(buffer, combined[max(0, len(combined)-keep):])
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return zero, readErr
		}
	}
	tail := buffer[:tailSize]
	var publisher []byte
	if trust != nil {
		if len(tail) != keep || !bytes.Equal(tail[512:528], publisherMagic) {
			return zero, fmt.Errorf("image publisher signature is missing; select a signed OneKVM image")
		}
		publisher = tail[512:]
		tail = tail[:512]
		total -= PublisherSector
	}
	info, err := parseMetadata(tail, total)
	if err != nil {
		return zero, err
	}
	if expected != "" && info.Profile != expected {
		return zero, fmt.Errorf("wrong image type: expected %s, got %s", expected, info.Profile)
	}
	if hex.EncodeToString(h.Sum(nil)) != info.PayloadSHA256 {
		return zero, fmt.Errorf("payload SHA-256 mismatch")
	}
	h.Write(tail[:480])
	if hex.EncodeToString(h.Sum(nil)) != info.ImageSHA256 {
		return zero, fmt.Errorf("trailer SHA-256 mismatch")
	}
	if publisher != nil {
		h.Write(tail[480:])
		if err := verifyPublisher(publisher, total, h.Sum(nil), info.Profile, trust); err != nil {
			return zero, err
		}
		h.Write(publisher)
		info.PublisherFileSHA256 = hex.EncodeToString(h.Sum(nil))
	}
	if info.Profile == "pro-emmc" {
		if legacyPrefixZero && info.PayloadSize > proLegacyRootOffset && info.PayloadSize <= proLegacyRootOffset+128*MiB {
			fstype, used, ok := rootImageInfo(proLegacyRootHeader[:proLegacyRootBytes])
			if !ok {
				return zero, fmt.Errorf("unsupported Pro eMMC payload geometry")
			}
			if used < 4096 || used > uint64(info.PayloadSize-proLegacyRootOffset) {
				return zero, fmt.Errorf("invalid root filesystem payload")
			}
			info.BootStart, info.BootSectors = 306688, 262144
			info.RootStart = proLegacyRootOffset / 512
			info.RootSectors = (info.PayloadSize - proLegacyRootOffset) / 512
			info.RootBytes = int64(used)
			info.RootFSType = fstype
		} else if modernPrefixZero && info.PayloadSize > proModernRootOffset && info.PayloadSize <= proModernRootOffset+128*MiB {
			fstype, used, ok := rootImageInfo(proModernRootHeader[:proModernRootBytes])
			if !ok {
				return zero, fmt.Errorf("unsupported Pro eMMC payload geometry")
			}
			if used < 4096 || used > uint64(info.PayloadSize-proModernRootOffset) {
				return zero, fmt.Errorf("invalid root filesystem payload")
			}
			info.BootStart, info.BootSectors = 40960, 262144
			info.RootStart = proModernRootOffset / 512
			info.RootSectors = (info.PayloadSize - proModernRootOffset) / 512
			info.RootBytes = int64(used)
			info.RootFSType = fstype
		} else {
			return zero, fmt.Errorf("unsupported Pro eMMC payload geometry")
		}
	} else {
		if len(header) != 512 {
			return zero, fmt.Errorf("missing MBR")
		}
		info.BootStart, info.BootSectors, err = sdGeometry(header, info.PayloadSize, info.Profile)
		if err != nil {
			return zero, err
		}
		u32 := func(i int) uint32 { return binary.LittleEndian.Uint32(header[i:]) }
		fstype, used, ok := rootImageInfo(rootHeader[:rootBytes])
		if !ok || used < 4096 || used > uint64(u32(474))*512 {
			return zero, fmt.Errorf("invalid root filesystem payload")
		}
		info.RootStart = int64(u32(470))
		info.RootSectors = int64(u32(474))
		info.RootBytes = int64(used)
		info.RootFSType = fstype
	}
	// V2 binds the complete filesystem, hash tree and RS(255,253) parity
	// to the signed payload. A v1 reader must reject this before writing.
	if binary.LittleEndian.Uint16(tail[16:]) == 2 {
		blocks := (info.RootBytes + 4095) / 4096
		protected := blocks
		for blocks > 1 {
			blocks = (blocks + 127) / 128
			protected += blocks
		}
		length := (protected + 2*((protected+252)/253)) * 4096
		if length != info.RootSectors*512 || info.RootStart*512+length != info.PayloadSize {
			return zero, fmt.Errorf("invalid root filesystem payload")
		}
		info.RootBytes = length
	}
	return info, nil
}

// rootHeaderSize covers the SquashFS superblock and the EROFS superblock at
// byte 1024.
const rootHeaderSize = 1024 + 128

// rootImageUsed returns the bytes used by a SquashFS or EROFS root image from
// its header. Images stay below 4 GiB; EROFS 48-bit block counts are rejected.
func rootImageUsed(h []byte) (uint64, bool) {
	_, used, ok := rootImageInfo(h)
	return used, ok
}

func rootImageInfo(h []byte) (string, uint64, bool) {
	if len(h) >= 48 && string(h[:4]) == "hsqs" {
		return "squashfs", binary.LittleEndian.Uint64(h[40:]), true
	}
	if len(h) < rootHeaderSize || binary.LittleEndian.Uint32(h[1024:]) != 0xE0F5E1E2 {
		return "", 0, false
	}
	sb := h[1024:]
	bits := sb[12]
	if bits < 9 || bits > 16 || binary.LittleEndian.Uint32(sb[80:])&0x80 != 0 {
		return "", 0, false
	}
	return "erofs", uint64(binary.LittleEndian.Uint32(sb[36:])) << bits, true
}

// A release carrier contains a boot filesystem sized for its files and a
// read-only root partition sized for its payload. Firstboot builds the final
// layout.
func sdGeometry(header []byte, payload int64, profile string) (int64, int64, error) {
	if len(header) != 512 {
		return 0, 0, fmt.Errorf("missing MBR")
	}
	boot, diskID := int64(1), uint32(0x4f4b564d)
	if profile == "pro-sd" {
		boot, diskID = 2048, 0x4f4b5650
	}
	u32 := func(i int) uint32 { return binary.LittleEndian.Uint32(header[i:]) }
	size := int64(u32(458))
	root := (boot + size + 2047) / 2048 * 2048
	if !bytes.Equal(header[510:], []byte{0x55, 0xaa}) || u32(440) != diskID || header[446] != 128 || (header[450] != 12 && header[450] != 14) ||
		int64(u32(454)) != boot || size < 32768 || size > 262144 || size%2048 != 0 || header[466] != 131 || int64(u32(470)) != root || u32(474) == 0 || u32(474) > 262144 ||
		(root+int64(u32(474)))*512 != payload || !allZero(header[478:510]) {
		return 0, 0, fmt.Errorf("unsupported SD carrier geometry")
	}
	return boot, size, nil
}

// WithProgress reports bytes read from r, using the known input length.
func WithProgress(r io.Reader, total int64, progress Progress) io.Reader {
	return &progressReader{Reader: r, total: total, progress: progress}
}
