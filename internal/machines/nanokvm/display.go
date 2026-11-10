package nanokvm

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// The image's own initramfs carries a display module built for the same
// kernel as the recovery FIT. Only that module is copied into the RAM
// installer; images without it install with the factory boot screen.
const (
	installingOLEDPath   = "usr/lib/onekvm-initramfs/onekvm-installing-oled.ko"
	installingOLEDFile   = "onekvm-installing-oled.ko"
	installingOLEDState  = "/sys/module/onekvm_installing_oled/parameters/state"
	maxNativeRamdisk     = 64 << 20
	maxInstallingOLEDKO  = 1 << 20
	lz4LegacyMagic       = 0x184c2102
	lz4LegacyBlockLimit  = 8 << 20
	cpioNewcHeaderLength = 110
)

// installingOLEDModule returns nil when the ramdisk has no usable module.
func installingOLEDModule(ramdisk []byte) []byte {
	archive, err := unpackRamdisk(ramdisk)
	if err != nil {
		return nil
	}
	module, err := cpioFile(archive, installingOLEDPath)
	if err != nil || len(module) > maxInstallingOLEDKO || !bytes.HasPrefix(module, []byte("\x7fELF")) {
		return nil
	}
	return module
}

func unpackRamdisk(data []byte) ([]byte, error) {
	switch {
	case len(data) >= 4 && binary.LittleEndian.Uint32(data) == lz4LegacyMagic:
		return lz4Legacy(data[4:])
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer z.Close()
		out, err := io.ReadAll(io.LimitReader(z, maxNativeRamdisk+1))
		if err == nil && len(out) > maxNativeRamdisk {
			err = errors.New("ramdisk too large")
		}
		return out, err
	case bytes.HasPrefix(data, []byte("070701")):
		return data, nil
	}
	return nil, errors.New("unsupported ramdisk compression")
}

// lz4Legacy decodes the kernel's legacy LZ4 container (lz4 -l). The stream
// ends at its end, at zero padding, or where another archive starts.
func lz4Legacy(data []byte) ([]byte, error) {
	var out []byte
	for len(data) >= 4 {
		size := binary.LittleEndian.Uint32(data)
		if size == 0 || size == lz4LegacyMagic {
			break
		}
		data = data[4:]
		if uint64(size) > uint64(len(data)) || size > lz4LegacyBlockLimit {
			return nil, errors.New("truncated LZ4 block")
		}
		var err error
		if out, err = lz4Block(out, data[:size]); err != nil {
			return nil, err
		}
		data = data[size:]
	}
	return out, nil
}

func lz4Block(out, in []byte) ([]byte, error) {
	start := len(out)
	length := func(n int) (int, error) {
		if n != 15 {
			return n, nil
		}
		for {
			if len(in) == 0 {
				return 0, errors.New("truncated LZ4 length")
			}
			b := int(in[0])
			in = in[1:]
			n += b
			if n > maxNativeRamdisk {
				return 0, errors.New("LZ4 length too large")
			}
			if b != 255 {
				return n, nil
			}
		}
	}
	for len(in) > 0 {
		token := in[0]
		in = in[1:]
		literals, err := length(int(token >> 4))
		if err != nil {
			return nil, err
		}
		if literals > len(in) || len(out)+literals > maxNativeRamdisk {
			return nil, errors.New("invalid LZ4 literals")
		}
		out = append(out, in[:literals]...)
		in = in[literals:]
		if len(in) == 0 {
			break // The last sequence has literals only.
		}
		if len(in) < 2 {
			return nil, errors.New("truncated LZ4 offset")
		}
		offset := int(binary.LittleEndian.Uint16(in))
		in = in[2:]
		match, err := length(int(token & 15))
		if err != nil {
			return nil, err
		}
		match += 4
		if offset == 0 || offset > len(out)-start || len(out)+match > maxNativeRamdisk {
			return nil, errors.New("invalid LZ4 match")
		}
		from := len(out) - offset
		for i := 0; i < match; i++ { // Matches may overlap their own output.
			out = append(out, out[from+i])
		}
	}
	return out, nil
}

func cpioFile(archive []byte, want string) ([]byte, error) {
	align := func(n int) int { return (n + 3) &^ 3 }
	for pos := 0; pos+cpioNewcHeaderLength <= len(archive); {
		header := archive[pos : pos+cpioNewcHeaderLength]
		if string(header[:6]) != "070701" {
			if header[0] == 0 { // Padding between concatenated archives.
				pos += 4
				continue
			}
			return nil, errors.New("invalid cpio header")
		}
		field := func(i int) (int, error) {
			v, err := strconv.ParseUint(string(header[6+8*i:14+8*i]), 16, 32)
			return int(v), err
		}
		mode, err1 := field(1)
		size, err2 := field(6)
		nameSize, err3 := field(11)
		if err := errors.Join(err1, err2, err3); err != nil || nameSize < 1 {
			return nil, errors.New("invalid cpio header")
		}
		nameEnd := pos + cpioNewcHeaderLength + nameSize
		dataStart := align(nameEnd)
		if nameEnd > len(archive) || size > len(archive)-dataStart || dataStart > len(archive) {
			return nil, errors.New("truncated cpio entry")
		}
		name := strings.TrimPrefix(string(archive[pos+cpioNewcHeaderLength:nameEnd-1]), "./")
		if name == "TRAILER!!!" {
			pos = align(dataStart + size)
			continue
		}
		if name == want && mode&unix.S_IFMT == unix.S_IFREG {
			return bytes.Clone(archive[dataStart : dataStart+size]), nil
		}
		pos = align(dataStart + size)
	}
	return nil, fmt.Errorf("%s not found", want)
}

// RecoveryDisplay drives the SD card writing phase on the OLED. The factory
// boot screen stays when the module is absent or the OLED cannot be reached.
func (m Machine) RecoveryDisplay() func(string) {
	if os.Getenv("ONEKVM_INITRAMFS") != "1" || !m.Matches("/") {
		return nil
	}
	file, err := os.Open("/" + installingOLEDFile)
	if err != nil {
		return nil
	}
	err = unix.FinitModule(int(file.Fd()), "mode=install step=0", 0)
	file.Close()
	if err != nil && !errors.Is(err, unix.EEXIST) {
		fmt.Fprintln(os.Stderr, "Recovery display unavailable:", err)
		return nil
	}
	return func(state string) {
		value := recoveryOLEDState(state)
		if value == "" {
			return
		}
		if err := os.WriteFile(installingOLEDState, []byte(value+"\n"), 0); err != nil {
			fmt.Fprintln(os.Stderr, "Recovery display:", err)
		}
	}
}

func recoveryOLEDState(state string) string {
	switch state {
	case "preparing":
		return "install 0"
	case "writing":
		return "write 0"
	case "finishing":
		return "write 100"
	case "error":
		return "error 0"
	}
	phase, percent, ok := strings.Cut(state, " ")
	value, err := strconv.Atoi(percent)
	if !ok || err != nil || value < 0 || value > 100 {
		return ""
	}
	kind := map[string]string{"reading": "read", "checking": "check", "writing": "write"}[phase]
	if kind == "" {
		return ""
	}
	return kind + " " + percent
}
