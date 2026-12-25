// Package image reads OS images and finds their published checksums.
package image

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/system"
)

func compressed(path string) (bool, error) {
	switch {
	case strings.HasSuffix(path, ".img.xz"):
		return true, nil
	case strings.HasSuffix(path, ".img"):
		return false, nil
	}
	return false, fmt.Errorf("%s: expected an .img.xz or .img file", path)
}

// Open streams the uncompressed image. Closing early stops the decompressor.
func Open(ctx context.Context, r system.Runner, path string) (io.ReadCloser, error) {
	xz, err := compressed(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil || !xz {
		return f, err
	}
	f.Close() // only checked that it is readable
	pr, pw := io.Pipe()
	go func() {
		cmd := Decompress(path)
		cmd.Stdout = pw
		pw.CloseWithError(r.Run(ctx, cmd))
	}()
	return pr, nil
}

// Decompress is the command that writes the uncompressed image to its output.
func Decompress(path string) system.Cmd {
	return system.Cmd{Name: "xz", Args: []string{"--decompress", "--stdout", "--", path}}
}

// Size is the uncompressed size in bytes.
func Size(ctx context.Context, r system.Runner, path string) (int64, error) {
	xz, err := compressed(path)
	if err != nil {
		return 0, err
	}
	if !xz {
		info, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return info.Size(), nil
	}
	out, err := system.Output(ctx, r, system.Cmd{Name: "xz", Args: []string{"--robot", "--list", "--", path}})
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(out)) {
		if f := strings.Fields(line); len(f) > 4 && f[0] == "totals" {
			return strconv.ParseInt(f[4], 10, 64)
		}
	}
	return 0, fmt.Errorf("%s: xz did not report a size", path)
}

func Table(ctx context.Context, r system.Runner, path string) (layout.Table, error) {
	src, err := Open(ctx, r, path)
	if err != nil {
		return layout.Table{}, err
	}
	defer src.Close()
	table, err := readTable(src)
	if err != nil {
		return table, fmt.Errorf("%s: %w", path, err)
	}
	return table, nil
}

// TableFrom reads the table from the start of an .img.xz stream. It returns
// before src is used up; the caller must then close src to stop the
// decompressor.
func TableFrom(ctx context.Context, r system.Runner, src io.Reader) (layout.Table, error) {
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		// With more threads xz can wait for more input before it writes what it has.
		pw.CloseWithError(r.Run(ctx, system.Cmd{Name: "xz", Args: []string{"--decompress", "--stdout", "--threads=1"}, Stdin: src, Stdout: pw}))
	}()
	return readTable(pr)
}

func readTable(src io.Reader) (layout.Table, error) {
	sector := make([]byte, layout.SectorSize)
	if _, err := io.ReadFull(src, sector); err != nil {
		return layout.Table{}, err
	}
	return layout.ReadTable(sector)
}

var (
	officialName = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-raspios-[a-z]+-(arm64|armhf)(?:-(lite|full))?\.img\.xz$`)
	sha256Hex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// publishedURL is where Raspberry Pi publishes the checksum for an official
// image, or "" for any other file name.
func publishedURL(name string) string {
	m := officialName.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	series := "raspios_" + m[2]
	if m[3] != "" {
		series = "raspios_" + m[3] + "_" + m[2]
	}
	return fmt.Sprintf("https://downloads.raspberrypi.com/%s/images/%[1]s-%s/%s.sha256", series, m[1], name)
}

type Getter func(ctx context.Context, url string) ([]byte, error)

// Checksum looks for <image>.sha256 next to the image, then online.
func Checksum(ctx context.Context, get Getter, path string) (string, error) {
	if raw, err := os.ReadFile(path + ".sha256"); err == nil {
		return ParseChecksum(raw)
	}
	url := publishedURL(filepath.Base(path))
	if url == "" {
		return "", errors.New("no published checksum is known for this file name")
	}
	raw, err := get(ctx, url)
	if err != nil {
		return "", err
	}
	return ParseChecksum(raw)
}

// ParseChecksum reads the contents of a .sha256 file.
func ParseChecksum(raw []byte) (string, error) {
	if f := strings.Fields(string(raw)); len(f) > 0 {
		if sum := strings.ToLower(f[0]); sha256Hex.MatchString(sum) {
			return sum, nil
		}
	}
	return "", errors.New("the checksum file does not contain a SHA-256 checksum")
}

// Download is the Getter for real use.
func Download(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4096))
}
