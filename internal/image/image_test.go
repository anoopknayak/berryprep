package image

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anoopknayak/berryprep/internal/system"
)

const sum = "32c714792587ada27dc9fb56fce9fe6f5232705d2321635ee6866078427e8e34"

// writeImage stores the real partition table followed by filler, as .img and .img.xz.
func writeImage(t *testing.T) (plain, packed string, content []byte) {
	t.Helper()
	mbr, err := os.ReadFile("../layout/testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	content = append(mbr, bytes.Repeat([]byte("raspberry"), 500_000)...)
	plain = filepath.Join(t.TempDir(), "my os.img")
	if err := os.WriteFile(plain, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("xz", "--keep", "-0", plain).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return plain, plain + ".xz", content
}

func TestPlainAndCompressedImagesReadTheSame(t *testing.T) {
	plain, packed, content := writeImage(t)
	for _, path := range []string{plain, packed} {
		r, err := Open(t.Context(), system.Exec{}, path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("%s: read %d bytes, %v", path, len(got), err)
		}
		r.Close()

		size, err := Size(t.Context(), system.Exec{}, path)
		if err != nil || size != int64(len(content)) {
			t.Errorf("%s: Size = %d, %v, want %d", path, size, err, len(content))
		}
		table, err := Table(t.Context(), system.Exec{}, path)
		if err != nil || table.DiskID != 0x22d631a0 {
			t.Errorf("%s: Table = %+v, %v", path, table, err)
		}
	}
}

// The rest of the stream never arrives, as with a download that is only
// looked at.
func TestTableFromNeedsOnlyTheStart(t *testing.T) {
	content, err := os.ReadFile("../layout/testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	// xz waits for a full input buffer, so the filler must not compress away.
	random := rand.New(rand.NewPCG(1, 2))
	for range 1 << 20 {
		content = append(content, byte(random.Uint32()))
	}
	cmd := exec.Command("xz", "--stdout", "-0")
	cmd.Stdin = bytes.NewReader(content)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	rest, w := io.Pipe()
	defer w.Close()
	table, err := TableFrom(t.Context(), system.Exec{}, io.MultiReader(bytes.NewReader(raw[:len(raw)/2]), rest))
	if err != nil || table.DiskID != 0x22d631a0 {
		t.Errorf("TableFrom = %+v, %v", table, err)
	}
}

func TestTableFromReportsOtherData(t *testing.T) {
	if table, err := TableFrom(t.Context(), system.Exec{}, strings.NewReader("<html>not found</html>")); err == nil {
		t.Errorf("TableFrom = %+v without an error", table)
	}
}

func TestDamagedImageIsReported(t *testing.T) {
	_, packed, _ := writeImage(t)
	raw, _ := os.ReadFile(packed)
	if err := os.WriteFile(packed, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(t.Context(), system.Exec{}, packed)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := io.Copy(io.Discard, r); err == nil {
		t.Error("truncated archive read without an error")
	}
}

func TestOtherFormatsAreRefused(t *testing.T) {
	for _, name := range []string{"os.zip", "os.img.gz", "notes.txt"} {
		if _, err := Open(t.Context(), system.Exec{}, name); err == nil || !strings.Contains(err.Error(), ".img.xz") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestPublishedURL(t *testing.T) {
	const base = "https://downloads.raspberrypi.com/"
	for name, want := range map[string]string{
		"2026-12-24-raspios-trixie-arm64-lite.img.xz": base + "raspios_lite_arm64/images/raspios_lite_arm64-2026-12-24/2026-12-24-raspios-trixie-arm64-lite.img.xz.sha256",
		"2026-12-24-raspios-trixie-armhf.img.xz":      base + "raspios_armhf/images/raspios_armhf-2026-12-24/2026-12-24-raspios-trixie-armhf.img.xz.sha256",
		"2026-12-24-raspios-trixie-arm64-full.img.xz": base + "raspios_full_arm64/images/raspios_full_arm64-2026-12-24/2026-12-24-raspios-trixie-arm64-full.img.xz.sha256",
		"ubuntu-24.04-server.img.xz":                  "",
	} {
		if got := publishedURL(name); got != want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
	}
}

func TestChecksumSources(t *testing.T) {
	dir := t.TempDir()
	official := filepath.Join(dir, "2026-12-24-raspios-trixie-arm64-lite.img.xz")
	custom := filepath.Join(dir, "custom.img.xz")
	online := func(context.Context, string) ([]byte, error) { return []byte(sum + "  file.img.xz\n"), nil }
	offline := func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }
	notFound := func(context.Context, string) ([]byte, error) { return []byte("<html>not found</html>"), nil }

	if got, err := Checksum(t.Context(), online, official); err != nil || got != sum {
		t.Errorf("published: %q, %v", got, err)
	}
	for name, get := range map[string]Getter{"offline": offline, "not a checksum": notFound} {
		if got, err := Checksum(t.Context(), get, official); err == nil {
			t.Errorf("%s: got %q without an error", name, got)
		}
	}
	if _, err := Checksum(t.Context(), online, custom); err == nil {
		t.Error("custom image: a checksum was made up")
	}

	if err := os.WriteFile(custom+".sha256", []byte(strings.ToUpper(sum)+" *custom.img.xz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Checksum(t.Context(), offline, custom); err != nil || got != sum {
		t.Errorf("file next to the image: %q, %v", got, err)
	}
}
