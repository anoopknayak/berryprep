package pipeline

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anoopknayak/rpi-provision/internal/layout"
	"github.com/anoopknayak/rpi-provision/internal/system"
)

var errStop = errors.New("needs root from here on")

// onFile runs the real tools without sudo on a file that plays the card. It
// stops where a file no longer works like a disk.
type onFile struct{ system.Exec }

func (f onFile) Run(ctx context.Context, c system.Cmd) error {
	c.Sudo = false
	switch c.Name {
	case "lsblk":
		_, err := io.WriteString(c.Stdout, `{"blockdevices":[]}`)
		return err
	case "udevadm":
		return nil
	case "mkfs.ext4", "mount":
		return errStop
	}
	return f.Exec.Run(ctx, c)
}

// Fakes accept any arguments; this proves that the real tools do too.
func TestRealToolsAcceptOurCommands(t *testing.T) {
	const gib = int64(1) << 30
	dir := t.TempDir()
	mbr, err := os.ReadFile("../layout/testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	table, err := layout.ReadTable(mbr)
	if err != nil {
		t.Fatal(err)
	}
	// Not a multiple of dd's block size, like some published images.
	content := append(mbr, bytes.Repeat([]byte("raspberry pi os\n"), (5<<20)/16)...)
	plain := filepath.Join(dir, "os.img")
	if err := os.WriteFile(plain, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("xz", "-0", plain).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	card := filepath.Join(dir, "card")
	f, err := os.Create(card)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(16*gib), f.Close()); err != nil { // sparse
		t.Fatal(err)
	}
	old := exec.Command("sfdisk", "--quiet", card)
	old.Stdin = strings.NewReader("label: gpt\nsize=1GiB\n")
	if out, err := old.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	job := newJob(t)
	job.Disk, job.DiskBytes, job.Partitions = card, 16*gib, nil
	job.Image, job.SHA256, job.ImageBytes, job.Table = plain+".xz", "", int64(len(content)), table
	if job.Plan, err = layout.New(table, job.DiskBytes, layout.Choice{SeparateHome: true, Root: 9 * gib}); err != nil {
		t.Fatal(err)
	}
	if err := (Pipeline{Runner: onFile{}}).Provision(t.Context(), job); !errors.Is(err, errStop) {
		t.Fatalf("err = %v, want to get as far as creating the home filesystem", err)
	}

	out, err := exec.Command("sfdisk", "--dump", card).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(string(out)), "")
	for _, want := range []string{"label:dos", "label-id:0x0000beef",
		"start=16384,size=1048576,type=c", "start=1064960,size=18874368,type=83", "start=19939328,size="} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing from the partition table:\n%s", want, out)
		}
	}
	written := make([]byte, len(content))
	r, err := os.Open(card)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := io.ReadFull(r, written); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written[512:], content[512:]) {
		t.Error("partitioning damaged the image")
	}
}
