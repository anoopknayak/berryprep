package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/system"
)

const (
	cmdline = "console=tty1 root=PARTUUID=22d631a0-02 rootwait resize\n"
	fstab   = "PARTUUID=22d631a0-01  /boot/firmware  vfat  defaults  0  2\nPARTUUID=22d631a0-02  /  ext4  defaults  0  1\n"
)

// fakeCard stands in for the disk tools: it remembers what was written and
// answers reads from it.
type fakeCard struct {
	card    []byte
	ran     []string
	stdin   map[string]string // last input per command line prefix
	files   map[string]string // written through tee, by path below the mount directory
	mounts  []string          // currently mounted directories
	automnt []string          // reported by lsblk, as a desktop's automounter would cause
	fail    string            // substring of a command that must fail
	corrupt bool
	onRun   func(system.Cmd)
}

func newFake() *fakeCard {
	return &fakeCard{stdin: map[string]string{}, files: map[string]string{}}
}

func arg(c system.Cmd, prefix string) string {
	for _, a := range c.Args {
		if v, ok := strings.CutPrefix(a, prefix); ok {
			return v
		}
	}
	return ""
}

func (f *fakeCard) Run(ctx context.Context, c system.Cmd) error {
	line := c.String()
	f.ran = append(f.ran, line)
	if f.onRun != nil {
		f.onRun(c)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.fail != "" && strings.Contains(line, f.fail) {
		return errors.New("simulated failure")
	}
	last := ""
	if len(c.Args) > 0 {
		last = c.Args[len(c.Args)-1]
	}
	switch {
	case c.Name == "dd" && arg(c, "of=") != "":
		data, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		f.card = data
	case c.Name == "dd":
		data := bytes.Clone(f.card)
		if f.corrupt {
			data[len(data)/2] ^= 1
		}
		_, err := c.Stdout.Write(data)
		return err
	case c.Name == "sfdisk":
		data, _ := io.ReadAll(c.Stdin)
		f.stdin["sfdisk"] = string(data)
	case c.Name == "tee":
		data, _ := io.ReadAll(c.Stdin)
		f.files[short(last)] = string(data)
	case c.Name == "cat" && strings.HasSuffix(last, "cmdline.txt"):
		io.WriteString(c.Stdout, cmdline)
	case c.Name == "cat" && strings.HasSuffix(last, "fstab"):
		io.WriteString(c.Stdout, fstab)
	case c.Name == "cat" && strings.HasSuffix(last, "config.txt"):
		io.WriteString(c.Stdout, "arm_boost=1\n[all]\n")
	case c.Name == "openssl":
		data, _ := io.ReadAll(c.Stdin)
		f.stdin["openssl"] = string(data)
		io.WriteString(c.Stdout, "$6$salt$hash\n")
	case c.Name == "mount":
		f.mounts = append(f.mounts, last)
	case c.Name == "umount":
		f.mounts = slices.DeleteFunc(f.mounts, func(m string) bool { return m == last })
		f.automnt = slices.DeleteFunc(f.automnt, func(m string) bool { return m == last })
	case c.Name == "lsblk":
		quoted := []string{"null"}
		for _, m := range f.automnt {
			quoted = append(quoted, fmt.Sprintf("%q", m))
		}
		fmt.Fprintf(c.Stdout, `{"blockdevices":[{"path":"/dev/sde","mountpoints":[%s]}]}`, strings.Join(quoted, ","))
	}
	return nil
}

// short drops the random mount directory: /tmp/x123/root/etc/fstab -> root/etc/fstab.
func short(path string) string {
	parts := strings.Split(strings.TrimPrefix(path, os.TempDir()+"/"), "/")
	return strings.Join(parts[1:], "/")
}

// index finds a command line, preferring an exact match over a partial one.
func (f *fakeCard) index(sub string) int {
	if i := slices.Index(f.ran, sub); i >= 0 {
		return i
	}
	return slices.IndexFunc(f.ran, func(line string) bool { return strings.Contains(line, sub) })
}

func (f *fakeCard) touchedDisk() bool {
	return slices.ContainsFunc(f.ran, func(line string) bool { return strings.HasPrefix(line, "sudo ") })
}

func newJob(t *testing.T) Job {
	t.Helper()
	content := bytes.Repeat([]byte("0123456789abcdef"), 32*1024) // 512 KiB
	path := filepath.Join(t.TempDir(), "os.img")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	return Job{
		Disk: "/dev/sde", DiskBytes: 3 << 20, Partitions: []string{"/dev/sde1", "/dev/sde2"},
		Image: path, SHA256: hex.EncodeToString(digest[:]), ImageBytes: int64(len(content)),
		Table: layout.Table{DiskID: 0x22d631a0},
		Plan: layout.Plan{
			Boot: layout.Extent{Start: 16384, Sectors: 1048576},
			Root: layout.Extent{Start: 1064960, Sectors: 25165824},
			Home: layout.Extent{Start: 26230784, Sectors: 36102144},
		},
		DiskID: 0xbeef, Erase: config.EraseQuick,
		Host: bootcfg.Host{Hostname: "mypi", User: "anoop", AuthorizedKey: "ssh-ed25519 AAAA"},
		Wifi: &bootcfg.Wifi{SSID: "net", Password: "password1", Country: "US"}, UserPassword: "hunter2",
	}
}

func TestProvision(t *testing.T) {
	fake, job := newFake(), newJob(t)
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	order := []string{
		"sudo wipefs --all /dev/sde1 /dev/sde2", "sudo wipefs --all /dev/sde", "of=/dev/sde", "if=/dev/sde", "sfdisk",
		"mkfs.ext4", "mount /dev/sde2", "mount /dev/sde1", "mount /dev/sde3", "umount", "sync",
	}
	for i := 1; i < len(order); i++ {
		a, b := fake.index(order[i-1]), fake.index(order[i])
		if a < 0 || b < 0 || a >= b {
			t.Errorf("%q (step %d) must come before %q (step %d) in:\n%s", order[i-1], a, order[i], b, strings.Join(fake.ran, "\n"))
		}
	}
	want, _ := os.ReadFile(job.Image)
	if !bytes.Equal(fake.card, want) {
		t.Error("the card does not hold the image")
	}
	if got := fake.stdin["sfdisk"]; got != job.Plan.Script(0xbeef) {
		t.Errorf("sfdisk input:\n%s", got)
	}

	for file, part := range map[string]string{
		"boot/cmdline.txt":              "root=PARTUUID=0000beef-02 rootwait cfg80211.ieee80211_regdom=US",
		"root/etc/fstab":                "PARTUUID=0000beef-03  /home",
		"boot/user-data":                `passwd: "$6$salt$hash"`,
		"boot/network-config":           `password: "password1"`,
		"root" + bootcfg.HomeDropInPath: "RequiresMountsFor=/home",
	} {
		if !strings.Contains(fake.files[file], part) {
			t.Errorf("%s = %q, want it to contain %q", file, fake.files[file], part)
		}
	}
	if fake.index("cp --archive") < 0 {
		t.Error("the image's home directories were not copied to the home partition")
	}
	if fake.stdin["openssl"] != "hunter2\n" {
		t.Errorf("password passed as %q", fake.stdin["openssl"])
	}
	if i := slices.IndexFunc(fake.ran, func(l string) bool {
		return strings.Contains(l, "hunter2") || strings.Contains(l, "password1")
	}); i >= 0 {
		t.Errorf("secret visible in the process list: %s", fake.ran[i])
	}
	if len(fake.mounts) != 0 {
		t.Errorf("still mounted: %v", fake.mounts)
	}
}

func TestNothingIsErasedWhenAPrecheckFails(t *testing.T) {
	tests := map[string]func(*Job, *Pipeline){
		"wrong checksum": func(j *Job, _ *Pipeline) { j.SHA256 = strings.Repeat("0", 64) },
		"missing image":  func(j *Job, _ *Pipeline) { j.Image += ".gone.img" },
		"device swapped": func(_ *Job, p *Pipeline) {
			p.Recheck = func(context.Context) error { return errors.New("the device changed") }
		},
		"data on the card, no erase chosen": func(j *Job, _ *Pipeline) { j.Erase = config.EraseUnset },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			fake, job := newFake(), newJob(t)
			p := Pipeline{Runner: fake}
			change(&job, &p)
			err := p.Provision(t.Context(), job)
			if err == nil {
				t.Fatal("no error")
			}
			if errors.Is(err, ErrIncomplete) {
				t.Error("an untouched card was reported as incomplete")
			}
			if fake.touchedDisk() {
				t.Errorf("privileged commands ran:\n%s", strings.Join(fake.ran, "\n"))
			}
		})
	}
}

// newFetchJob is a job whose image only exists once Fetch has run. The size is
// an estimate that is too small.
func newFetchJob(t *testing.T) Job {
	t.Helper()
	job := newJob(t)
	content, err := os.ReadFile(job.Image)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(job.Image); err != nil {
		t.Fatal(err)
	}
	job.ImageBytes = 4096
	job.Fetch = func(_ context.Context, progress func(int64, int64)) error {
		progress(int64(len(content)), int64(len(content)))
		return os.WriteFile(job.Image, content, 0o600)
	}
	return job
}

func TestDownloadComesFirst(t *testing.T) {
	fake, job := newFake(), newFetchJob(t)
	var order []string
	p := Pipeline{
		Runner: fake,
		Report: func(e Event) {
			if e.Steps != 7 {
				t.Errorf("%s: %d steps, want 7", e.Title, e.Steps)
			}
			if len(order) == 0 || order[len(order)-1] != e.Title {
				order = append(order, e.Title)
			}
		},
		Recheck: func(context.Context) error {
			if fake.touchedDisk() {
				t.Error("the card was touched before the last look at it")
			}
			order = append(order, "recheck")
			return nil
		},
	}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	want := []string{"Downloading image", "Checking image", "recheck", "Erasing card", "Writing image",
		"Verifying card", "Creating partitions", "Configuring"}
	if !slices.Equal(order, want) {
		t.Errorf("order = %q, want %q", order, want)
	}
	if fake.index("count=524288") < 0 {
		t.Errorf("verify did not read the size of the downloaded image:\n%s", strings.Join(fake.ran, "\n"))
	}
}

func TestFailedDownloadLeavesTheCardAlone(t *testing.T) {
	offline := errors.New("no network")
	ctx, cancel := context.WithCancel(t.Context())
	tests := map[string]struct {
		ctx   context.Context
		fetch func(context.Context, func(int64, int64)) error
		want  error
	}{
		"failed": {t.Context(), func(context.Context, func(int64, int64)) error { return offline }, offline},
		"cancelled": {ctx, func(ctx context.Context, _ func(int64, int64)) error {
			cancel()
			return ctx.Err()
		}, context.Canceled},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fake, job := newFake(), newFetchJob(t)
			job.Fetch = tt.fetch
			err := (Pipeline{Runner: fake}).Provision(tt.ctx, job)
			if !errors.Is(err, tt.want) || errors.Is(err, ErrIncomplete) {
				t.Errorf("err = %v, want only %v", err, tt.want)
			}
			if fake.touchedDisk() {
				t.Errorf("privileged commands ran:\n%s", strings.Join(fake.ran, "\n"))
			}
		})
	}
}

func TestDamagedDownload(t *testing.T) {
	fake, job := newFake(), newFetchJob(t)
	job.Image += ".xz"
	job.Fetch = func(context.Context, func(int64, int64)) error {
		return os.WriteFile(job.Image, []byte("cut off"), 0o600)
	}
	fake.fail = "xz " // it cannot read a damaged file either
	err := (Pipeline{Runner: fake}).Provision(t.Context(), job)
	if !errors.Is(err, ErrDamaged) || errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want only ErrDamaged", err)
	}
	got := sha256.Sum256([]byte("cut off"))
	for _, sum := range []string{hex.EncodeToString(got[:]), job.SHA256} {
		if !strings.Contains(err.Error(), sum) {
			t.Errorf("%q does not show the checksum %s", err, sum)
		}
	}
	if fake.touchedDisk() {
		t.Errorf("privileged commands ran:\n%s", strings.Join(fake.ran, "\n"))
	}
}

func TestVerificationCatchesABadCard(t *testing.T) {
	fake, job := newFake(), newJob(t)
	fake.corrupt = true
	err := (Pipeline{Runner: fake}).Provision(t.Context(), job)
	if err == nil || !strings.Contains(err.Error(), "read back") || !errors.Is(err, ErrIncomplete) {
		t.Errorf("err = %v", err)
	}
	if fake.index("sfdisk") >= 0 {
		t.Error("kept going after a failed verification")
	}
}

func TestShortImageIsCaught(t *testing.T) {
	fake, job := newFake(), newJob(t)
	job.ImageBytes++
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err == nil {
		t.Error("a truncated image was accepted")
	}
}

func TestUSBSSH(t *testing.T) {
	const profile = "root/etc/NetworkManager/system-connections/usb-gadget-shared.nmconnection"
	fake, job := newFake(), newJob(t)
	job.USBSSH = true
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got := fake.files["boot/config.txt"]; got != "arm_boost=1\n[all]\ndtoverlay=dwc2,dr_mode=peripheral\n" {
		t.Errorf("config.txt = %q", got)
	}
	if fake.files["root/etc/modules-load.d/usb-gadget.conf"] == "" || fake.files[profile] == "" {
		t.Errorf("USB files missing, wrote %v", fake.files)
	}
	if i := slices.IndexFunc(fake.ran, func(l string) bool {
		return strings.HasPrefix(l, "sudo chmod 600 ") && strings.HasSuffix(l, "usb-gadget-shared.nmconnection")
	}); i < 0 {
		t.Error("the network profile stays readable by others, so NetworkManager would ignore it")
	}

	off, job := newFake(), newJob(t)
	if err := (Pipeline{Runner: off}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if _, touched := off.files["boot/config.txt"]; touched || off.files[profile] != "" {
		t.Error("USB was set up without being asked for")
	}
}

func TestWholeCard(t *testing.T) {
	fake, job := newFake(), newJob(t)
	job.Plan.Home = layout.Extent{}
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"mkfs", "/dev/sde3", "cp "} {
		if i := fake.index(unwanted); i >= 0 {
			t.Errorf("ran %q", fake.ran[i])
		}
	}
	if strings.Contains(fake.files["root/etc/fstab"], "/home") {
		t.Error("fstab mounts a home partition that does not exist")
	}
	if _, has := fake.files["root"+bootcfg.HomeDropInPath]; has {
		t.Error("cloud-init waits for a home partition that does not exist")
	}
}

func TestBlankCardSkipsErasing(t *testing.T) {
	fake, job := newFake(), newJob(t)
	job.Blank, job.Erase, job.Partitions = true, config.EraseUnset, nil
	steps := 0
	p := Pipeline{Runner: fake, Report: func(e Event) { steps = e.Steps }}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if fake.index("wipefs") >= 0 || steps != 5 {
		t.Errorf("wipefs at %d, %d steps, want none and 5", fake.index("wipefs"), steps)
	}
}

func TestFullEraseZeroesTheWholeCard(t *testing.T) {
	fake, job := newFake(), newJob(t)
	job.Erase = config.EraseFull
	var erased []byte
	fake.onRun = func(c system.Cmd) {
		if c.Name == "dd" && arg(c, "if=") != "" {
			return
		}
		if erased == nil && c.Name == "dd" && fake.index("of=") == len(fake.ran)-1 {
			erased, _ = io.ReadAll(c.Stdin)
		}
	}
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if int64(len(erased)) != job.DiskBytes || len(bytes.Trim(erased, "\x00")) != 0 {
		t.Errorf("wrote %d bytes, want %d zeros", len(erased), job.DiskBytes)
	}
}

func TestMountsAreReleasedAfterAFailure(t *testing.T) {
	for _, step := range []string{"cat ", "tee ", "cp ", "mount /dev/sde3"} {
		t.Run(step, func(t *testing.T) {
			fake, job := newFake(), newJob(t)
			fake.fail = step
			err := (Pipeline{Runner: fake}).Provision(t.Context(), job)
			if !errors.Is(err, ErrIncomplete) {
				t.Errorf("err = %v, want ErrIncomplete", err)
			}
			if len(fake.mounts) != 0 {
				t.Errorf("still mounted: %v", fake.mounts)
			}
		})
	}
}

func TestCancelWhileConfiguringStillUnmounts(t *testing.T) {
	fake, job := newFake(), newJob(t)
	ctx, cancel := context.WithCancel(t.Context())
	fake.onRun = func(c system.Cmd) {
		if c.Name == "tee" {
			cancel()
		}
	}
	err := (Pipeline{Runner: fake}).Provision(ctx, job)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrIncomplete) {
		t.Errorf("err = %v", err)
	}
	if len(fake.mounts) != 0 {
		t.Errorf("still mounted: %v", fake.mounts)
	}
}

func TestDesktopAutomountsAreReleasedFirst(t *testing.T) {
	fake, job := newFake(), newJob(t)
	fake.automnt = []string{"/media/me/bootfs"}
	if err := (Pipeline{Runner: fake}).Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if a, b := fake.index("umount -- /media/me/bootfs"), fake.index("sfdisk"); a < 0 || a > b {
		t.Errorf("umount at %d, sfdisk at %d", a, b)
	}
}

func TestProgress(t *testing.T) {
	fake, job := newFake(), newJob(t)
	var events []Event
	p := Pipeline{Runner: fake, Report: func(e Event) { events = append(events, e) }}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	last := map[string]Event{}
	step := 0
	for _, e := range events {
		if e.Step < step || e.Steps != 6 {
			t.Errorf("step %d of %d after step %d", e.Step, e.Steps, step)
		}
		step = e.Step
		if e.Done < last[e.Title].Done || e.Done > e.Total {
			t.Errorf("%s: went from %d to %d of %d", e.Title, last[e.Title].Done, e.Done, e.Total)
		}
		last[e.Title] = e
	}
	if len(last) != 6 {
		t.Errorf("saw %d stages, want 6", len(last))
	}
	for title, e := range last {
		if e.Done != e.Total {
			t.Errorf("%s stopped at %d of %d", title, e.Done, e.Total)
		}
	}
}

func TestDryRunOnlyPrints(t *testing.T) {
	var out bytes.Buffer
	job := newJob(t)
	p := Pipeline{Runner: DryRunner{Out: &out, Table: job.Table}, DryRun: true}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wipefs", "sfdisk", "of=/dev/sde", "start=26230784", "mkfs.ext4", "umount"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q missing from:\n%s", want, out.String())
		}
	}
	for _, secret := range []string{"hunter2", "password1"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("dry run prints the secret %q", secret)
		}
	}
}

// The decompressor runs in the background, but its line belongs before dd's.
func TestDryRunListsCommandsInOrder(t *testing.T) {
	job := newJob(t)
	job.Image, job.SHA256 = filepath.Join(t.TempDir(), "os.img.xz"), ""
	if err := os.WriteFile(job.Image, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		var out bytes.Buffer
		p := Pipeline{Runner: DryRunner{Out: &out, Table: job.Table}, DryRun: true}
		if err := p.Provision(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		if xz, dd := strings.Index(out.String(), "xz "), strings.Index(out.String(), "of=/dev/sde"); xz < 0 || xz > dd {
			t.Fatalf("xz at %d, dd at %d in:\n%s", xz, dd, out.String())
		}
	}
}

func TestDryRunWithoutTheDownload(t *testing.T) {
	var out bytes.Buffer
	job := newFetchJob(t)
	job.Image += ".xz"
	job.Fetch = func(context.Context, func(int64, int64)) error {
		fmt.Fprintln(&out, "download the image")
		return nil
	}
	var titles []string
	p := Pipeline{
		Runner: DryRunner{Out: &out, Table: job.Table}, DryRun: true,
		Report: func(e Event) { titles = append(titles, e.Title) },
	}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if len(titles) == 0 || titles[0] != "Downloading image" {
		t.Errorf("steps = %q, want the download first", titles)
	}
	last := -1
	for _, want := range []string{"download the image", "wipefs", "xz --decompress", "of=/dev/sde", "count=4096"} {
		i := strings.Index(out.String(), want)
		if i <= last {
			t.Errorf("%q is missing or out of order in:\n%s", want, out.String())
		}
		last = i
	}
	if strings.Contains(out.String(), "--list") {
		t.Errorf("asked for the size of a file that does not exist:\n%s", out.String())
	}
}

func TestFormat(t *testing.T) {
	fake, job := newFake(), newJob(t)
	if err := (Pipeline{Runner: fake}).Format(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if a, b := fake.index("sudo wipefs --all /dev/sde"), fake.index("mkfs.vfat"); a < 0 || a > b {
		t.Errorf("wipefs at %d, mkfs.vfat at %d", a, b)
	}
	if !strings.Contains(fake.ran[fake.index("mkfs.vfat")], "/dev/sde1") {
		t.Error("formatted something other than the first partition")
	}
	if got := fake.stdin["sfdisk"]; !strings.Contains(got, "type=c") {
		t.Errorf("sfdisk input: %q", got)
	}
	if fake.index("of=") >= 0 {
		t.Error("format-only wrote an image")
	}
}
