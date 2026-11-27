package installer

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPublisher(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "publisher.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEKVM_IMAGE_TRUST", path)
	return key
}

func signFixture(t *testing.T, path, profile string, key *ecdsa.PrivateKey) string {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		t.Fatal(err)
	}
	var sector [PublisherSector]byte
	copy(sector[:16], publisherMagic)
	binary.LittleEndian.PutUint64(sector[16:24], uint64(size))
	copy(sector[24:56], h.Sum(nil))
	copy(sector[56:88], profile)
	digest := sha256.Sum256(sector[:88])
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(sector[88:90], uint16(len(signature)))
	copy(sector[90:], signature)
	if _, err := f.Write(sector[:]); err != nil {
		t.Fatal(err)
	}
	return path
}

func signedFixture(t *testing.T) string {
	t.Helper()
	return signFixture(t, fixtureImage(t), "nanokvm", testPublisher(t))
}

func TestVerifiedImageFileDevice(t *testing.T) {
	wrongKey := testPublisher(t)
	key := testPublisher(t)
	signed := signFixture(t, fixtureImage(t), "nanokvm", key)
	unsigned := fixtureImage(t)
	wrongSigner := signFixture(t, fixtureImage(t), "nanokvm", wrongKey)
	wrongProfile := signFixture(t, fixtureImage(t), "pro-sd", key)
	tampered := signFixture(t, fixtureImage(t), "nanokvm", key)
	f, err := os.OpenFile(tampered, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("tampered"), 4096); err != nil {
		t.Fatal(err)
	}
	f.Close()

	gzipped := filepath.Join(t.TempDir(), "image.img.gz")
	src, err := os.Open(signed)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	out, err := os.Create(gzipped)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(out)
	if _, err := io.Copy(gz, src); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	out.Close()

	d := downloadDevice(t)
	card, err := os.CreateTemp(t.TempDir(), "card")
	if err != nil {
		t.Fatal(err)
	}
	defer card.Close()
	original := bytes.Repeat([]byte{42}, 4096)
	if _, err := card.Write(original); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{unsigned, "signature is missing"}, {wrongSigner, "untrusted"}, {wrongProfile, "target"},
		{tampered, "SHA-256 mismatch"},
	} {
		file, _, err := OpenVerifiedDirect(context.Background(), d, tc.path, nil, nil, nil)
		if file != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got %v, want %s", tc.path, err, tc.want)
		}
		current, err := os.ReadFile(card.Name())
		if err != nil || !bytes.Equal(current, original) {
			t.Fatal("verification failure changed the target")
		}
	}
	verified, info, err := OpenVerifiedDirect(context.Background(), d, gzipped, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer verified.Close()
	if err := os.WriteFile(gzipped, []byte("source changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteVerifiedRange(card, verified, info, 0, nil); err != nil {
		t.Fatal(err)
	}
	sum, err := HashFile(card.Name(), nil)
	if err != nil || sum != info.PayloadSHA256 {
		t.Fatal("verified bytes were not written", err)
	}
}
