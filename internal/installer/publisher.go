package installer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const PublisherSector = 512
const publisherTrustPath = "/etc/onekvm/image-publishers.pem"
const publisherInitramfsFile = ".onekvm-image-publishers.pem"

var publisherMagic = []byte("ONEKVM-IMG-SIG\x00\x00")

// Release builds set this to the base64-encoded publisher certificate bundle.
var publisherTrustBase64 string

func publisherTrust() ([]byte, error) {
	path := os.Getenv("ONEKVM_IMAGE_TRUST")
	if path == "" {
		path = publisherTrustPath
		if os.Getpid() == 1 {
			path = "/" + publisherInitramfsFile
		}
	}
	input, err := os.Open(path)
	if err == nil {
		defer input.Close()
		data, err := io.ReadAll(io.LimitReader(input, 64*1024+1))
		if len(data) == 0 || len(data) > 64*1024 {
			return nil, fmt.Errorf("image publisher certificate bundle is empty or too large")
		}
		return data, err
	}
	if path != publisherTrustPath || !os.IsNotExist(err) {
		return nil, err
	}
	if publisherTrustBase64 == "" {
		return nil, fmt.Errorf("no trusted image publisher is configured")
	}
	return base64.StdEncoding.DecodeString(publisherTrustBase64)
}

func verifyPublisher(sector []byte, size int64, digest []byte, profile string, trust []byte) error {
	if len(sector) != PublisherSector || !bytes.Equal(sector[:16], publisherMagic) {
		return fmt.Errorf("image publisher signature is missing; select a signed OneKVM image")
	}
	sigSize := int(binary.LittleEndian.Uint16(sector[88:90]))
	profileField := make([]byte, 32)
	copy(profileField, profile)
	if binary.LittleEndian.Uint64(sector[16:24]) != uint64(size) ||
		!bytes.Equal(sector[24:56], digest) || !bytes.Equal(sector[56:88], profileField) ||
		sigSize < 8 || sigSize > 72 || !allZero(sector[90+sigSize:]) {
		return fmt.Errorf("image publisher metadata, digest or target does not match")
	}
	header := sha256.Sum256(sector[:88])
	for len(trust) > 0 {
		var block *pem.Block
		block, trust = pem.Decode(trust)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err == nil {
			key, ok := cert.PublicKey.(*ecdsa.PublicKey)
			if ok && key.Curve == elliptic.P256() && ecdsa.VerifyASN1(key, header[:], sector[90:90+sigSize]) {
				return nil
			}
		}
	}
	return fmt.Errorf("image publisher signature is untrusted or invalid")
}

func ImageAssetName(name string) string {
	name = strings.ToLower(name)
	for _, suffix := range []string{".gz", ".xz"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return name
}

func decodedImage(ctx context.Context, source io.Reader, consume func(io.Reader) error) error {
	reader := bufio.NewReaderSize(source, 64*1024)
	magic, err := reader.Peek(6)
	if err != nil {
		return fmt.Errorf("cannot read image header: %w", err)
	}
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		gzipReader, err := gzip.NewReader(reader)
		if err != nil {
			return err
		}
		defer gzipReader.Close()
		return consume(gzipReader)
	case bytes.Equal(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		cmd := exec.CommandContext(ctx, "xz", "--decompress", "--stdout", "--memlimit-decompress=16MiB", "--threads=1")
		cmd.Env = []string{"LC_ALL=C"}
		cmd.Stdin = reader
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err = cmd.Start(); err != nil {
			return fmt.Errorf("XZ images need the xz command: %w", err)
		}
		if err = consume(out); err != nil {
			_ = cmd.Process.Kill()
			_ = out.Close()
			_ = cmd.Wait()
			return err
		}
		if err = cmd.Wait(); err != nil {
			return fmt.Errorf("invalid XZ image or decoder memory limit exceeded: %w", err)
		}
		return nil
	default:
		return consume(reader)
	}
}

func readPublisherImage(ctx context.Context, input io.Reader, staging io.Writer, expected string, limit int64, progress Progress) (Image, error) {
	if limit <= 0 {
		limit = 4 * 1024 * MiB
	}
	trust, err := publisherTrust()
	if err != nil {
		return Image{}, err
	}
	var info Image
	err = decodedImage(ctx, contextReader{ctx, input}, func(decoded io.Reader) error {
		r := contextReader{ctx, WithProgress(io.LimitReader(decoded, limit+1), 0, progress)}
		var source io.Reader = r
		if staging != nil {
			source = io.TeeReader(source, staging)
		}
		var verifyErr error
		info, verifyErr = verifyImageStream(source, expected, limit, trust)
		return verifyErr
	})
	return info, err
}

func stagePublisherImage(ctx context.Context, input io.Reader, path, expected string, limit int64, progress Progress) (Image, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Image{}, err
	}
	info, err := readPublisherImage(ctx, input, file, expected, limit, progress)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return info, err
}

func openPublisherInput(path string) (*os.File, error) {
	if !strings.HasSuffix(ImageAssetName(path), ".img") {
		return nil, fmt.Errorf("select an .img, .img.gz or .img.xz image")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("image must be a regular file")
	}
	return file, nil
}

// OpenImageSnapshot verifies the image while saving it to private RAM, then
// hands back an open, unlinked file for operations that need random access.
func OpenImageSnapshot(ctx context.Context, source, expected string, limit int64, p Progress) (*os.File, Image, error) {
	input, err := openPublisherInput(source)
	if err != nil {
		return nil, Image{}, err
	}
	defer input.Close()
	memory, err := Memory("MemAvailable")
	if err != nil {
		return nil, Image{}, err
	}
	free, err := freeBytes("/run")
	if err != nil {
		return nil, Image{}, err
	}
	limit = min(limit, min(memory, free)-RAMReserve)
	if limit < 2*PublisherSector {
		return nil, Image{}, fmt.Errorf("insufficient RAM to verify the complete image")
	}
	dir, err := os.MkdirTemp("/run", ".onekvm-image-")
	if err != nil {
		return nil, Image{}, err
	}
	defer os.RemoveAll(dir)
	path := dir + "/image.img"
	info, err := stagePublisherImage(ctx, input, path, expected, limit, p)
	if err != nil {
		return nil, Image{}, err
	}
	file, err := os.Open(path)
	return file, info, err
}
