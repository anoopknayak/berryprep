package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/system"
)

// recorder accepts every command and lets reads return the last write.
type recorder struct {
	ran  []string
	card []byte
	fail string
}

func (r *recorder) Run(ctx context.Context, c system.Cmd) error {
	if c.Name == "xz" { // harmless, and its answers matter
		return system.Exec{}.Run(ctx, c)
	}
	line := c.String()
	r.ran = append(r.ran, line)
	if r.fail != "" && strings.Contains(line, r.fail) {
		return errors.New("simulated failure")
	}
	last := ""
	if len(c.Args) > 0 {
		last = c.Args[len(c.Args)-1]
	}
	switch {
	case c.Name == "dd" && c.Stdin != nil:
		r.card, _ = io.ReadAll(c.Stdin)
	case c.Name == "dd":
		c.Stdout.Write(r.card)
	case c.Name == "lsblk":
		io.WriteString(c.Stdout, `{"blockdevices":[]}`)
	case c.Name == "openssl":
		io.WriteString(c.Stdout, "$6$hash")
	case c.Name == "cat" && strings.HasSuffix(last, "fstab"):
		io.WriteString(c.Stdout, "PARTUUID=22d631a0-01 /boot/firmware vfat defaults 0 2\nPARTUUID=22d631a0-02 / ext4 defaults 0 1\n")
	case c.Name == "cat":
		io.WriteString(c.Stdout, "root=PARTUUID=22d631a0-02 resize")
	}
	return nil
}

type world struct {
	App
	runner *recorder
	out    *bytes.Buffer
	home   string
	config string // path
	disks  []device.Disk
	env    map[string]string
}

const baseConfig = `
image = %q
sha256 = %q
device = "sde"
erase = "quick"
hostname = "mypi"
[wifi]
ssid = "net"
country = "US"
[user]
name = "anoop"
`

func newWorld(t *testing.T) *world {
	t.Helper()
	mbr, err := os.ReadFile("../layout/testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	content := append(mbr, make([]byte, 64*1024)...)
	img := filepath.Join(dir, "custom.img")
	digest := sha256.Sum256(content)
	w := &world{
		runner: &recorder{}, out: &bytes.Buffer{}, home: filepath.Join(dir, "home"), config: filepath.Join(dir, "config.toml"),
		disks: []device.Disk{
			{Name: "sdd", Path: "/dev/sdd", Size: 1 << 40, Mountpoints: []string{"/"}},
			{Name: "sde", Path: "/dev/sde", Vendor: "Lexar", Model: "RW310", Transport: "usb", Removable: true,
				Size: 31914983424, TableType: "dos", Partitions: []device.Partition{{Path: "/dev/sde1"}}},
		},
		env: map[string]string{"RPI_USER_PASSWORD": "pw", "RPI_WIFI_PASSWORD": "password1"},
	}
	if err := errors.Join(os.WriteFile(img, content, 0o600),
		os.WriteFile(w.config, fmt.Appendf(nil, baseConfig, img, hex.EncodeToString(digest[:])), 0o600)); err != nil {
		t.Fatal(err)
	}
	w.App = App{
		Runner: w.runner, In: strings.NewReader(""), Out: w.out,
		Getenv: func(k string) string { return w.env[k] },
		Home:   w.home, Dir: dir, User: "me", Timezone: "UTC",
		Disks: func(context.Context) ([]device.Disk, error) { return w.disks, nil },
		Get:   func(context.Context, string) ([]byte, error) { return nil, errors.New("offline") },
		Catalog: catalog.Catalog{
			Base: "http://127.0.0.1:1", Dir: filepath.Join(dir, "cache"), Runner: system.Exec{}, // nothing listens there
		},
	}
	return w
}

const (
	newest = "2026-12-24-raspios-trixie-arm64-lite.img.xz"
	older  = "2026-12-18-raspios-trixie-arm64-lite.img.xz"
)

// online serves two versions of Lite like the real download server, and makes
// the config use the newest. It returns the uncompressed image.
func (w *world) online(t *testing.T, damaged bool) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(w.Dir, "custom.img"))
	if err != nil {
		t.Fatal(err)
	}
	packed, err := exec.Command("xz", "--stdout", filepath.Join(w.Dir, "custom.img")).Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(packed)
	if damaged {
		sum[0] ^= 1
	}
	mux := http.NewServeMux()
	const series = "/raspios_lite_arm64/images/"
	index := ""
	for _, name := range []string{older, newest} {
		dir := "raspios_lite_arm64-" + name[:10] + "/"
		index += fmt.Sprintf("<a href=%q>%s</a>\n", dir, dir)
		mux.HandleFunc(series+dir+"{$}", func(out http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(out, "<a href=%q>x</a> <a href=%q>x</a>", name, name+".sha256")
		})
		mux.HandleFunc(series+dir+name+".sha256", func(out http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(out, "%x  %s\n", sum, name)
		})
		mux.HandleFunc(series+dir+name, func(out http.ResponseWriter, r *http.Request) {
			http.ServeContent(out, r, name, time.Time{}, bytes.NewReader(packed))
		})
	}
	mux.HandleFunc(series+"{$}", func(out http.ResponseWriter, _ *http.Request) { io.WriteString(out, index) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	w.Catalog.Base = server.URL

	raw, _ := os.ReadFile(w.config)
	_, rest, _ := strings.Cut(string(raw), "device =")
	if err := os.WriteFile(w.config, []byte("device ="+rest+"[os]\nedition = \"lite\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return content
}

func TestOfficialImageIsDownloadedAndKept(t *testing.T) {
	w := newWorld(t)
	content := w.online(t, false)
	args := []string{"--config", w.config, "--confirm", "sde"}
	if err := w.Run(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(w.runner.card, content) {
		t.Error("the card does not hold the downloaded image")
	}
	if !exists(filepath.Join(w.Catalog.Dir, newest)) {
		t.Error("the download was not kept")
	}
	for _, want := range []string{newest, w.Catalog.Dir, "--clear-cache"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, w.out)
		}
	}

	// A dated version that was downloaded before needs no connection.
	w.Catalog.Base = "http://127.0.0.1:1"
	w.runner.card = nil
	if err := w.Run(t.Context(), append(args, "--os-version", "2026-12-24")); err != nil {
		t.Fatalf("offline with a kept download: %v", err)
	}
	if !bytes.Equal(w.runner.card, content) {
		t.Error("the kept image was not written")
	}
}

func TestDamagedDownloadLeavesTheCardAlone(t *testing.T) {
	w := newWorld(t)
	w.online(t, true)
	err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"})
	if err == nil || !strings.Contains(err.Error(), "run this again") {
		t.Errorf("err = %v", err)
	}
	if w.wrote() {
		t.Errorf("privileged commands ran: %q", w.runner.ran)
	}
	if exists(filepath.Join(w.Catalog.Dir, newest)) {
		t.Error("the damaged download would be used again")
	}
}

func TestUnreadableKeptDownloadIsReplaced(t *testing.T) {
	for name, breakIt := range map[string]func(path string) error{
		"cut off":        func(path string) error { return os.Truncate(path, 100) },
		"not an archive": func(path string) error { return os.WriteFile(path, []byte("junk"), 0o600) },
		"no checksum":    func(path string) error { return os.Truncate(path+".sha256", 0) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			content := w.online(t, false)
			args := []string{"--config", w.config, "--confirm", "sde"}
			if err := w.Run(t.Context(), args); err != nil {
				t.Fatal(err)
			}
			if err := breakIt(filepath.Join(w.Catalog.Dir, newest)); err != nil {
				t.Fatal(err)
			}
			w.runner.card = nil
			if err := w.Run(t.Context(), args); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(w.runner.card, content) {
				t.Error("the card does not hold a fresh download")
			}
		})
	}
}

func TestKeptDownloadsOfMissingListingsAreOffered(t *testing.T) {
	w := newWorld(t)
	full := filepath.Join(w.Catalog.Dir, "2026-12-24-raspios-trixie-arm64-full.img.xz")
	if err := errors.Join(os.MkdirAll(w.Catalog.Dir, 0o755), os.WriteFile(full, nil, 0o600),
		os.WriteFile(filepath.Join(w.Catalog.Dir, newest), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	lite, _ := catalog.Find("lite-arm64")
	got := w.unlisted([]catalog.Listing{{Edition: lite, Versions: []string{"2026-12-24"}}})
	if !slices.Equal(got, []string{full}) {
		t.Errorf("offered %q, want only %q", got, full)
	}
}

func TestDryRunDoesNotDownload(t *testing.T) {
	w := newWorld(t)
	w.online(t, false)
	if err := w.Run(t.Context(), []string{"--config", w.config, "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if exists(w.Catalog.Dir) || len(w.runner.ran) != 0 {
		t.Errorf("cache exists: %v, ran %q", exists(w.Catalog.Dir), w.runner.ran)
	}
	for _, want := range []string{"# download " + w.Catalog.Base, "xz ", "sfdisk"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, w.out)
		}
	}
}

func TestListAndClearNeedNoTools(t *testing.T) {
	w := newWorld(t)
	w.online(t, false)
	w.Missing = []string{"mkfs.vfat"}
	_ = w.Run(t.Context(), []string{"--list-os"}) // the other editions are not served
	if got := w.out.String(); !strings.Contains(got, "lite-arm64") || !strings.Contains(got, "2026-12-24  2026-12-18") {
		t.Errorf("list:\n%s", got)
	}

	kept, own := filepath.Join(w.Catalog.Dir, newest), filepath.Join(w.Catalog.Dir, "notes.txt")
	if err := errors.Join(os.MkdirAll(w.Catalog.Dir, 0o755), os.WriteFile(kept, []byte("x"), 0o600),
		os.WriteFile(own, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := w.Run(t.Context(), []string{"--clear-cache"}); err != nil {
		t.Fatal(err)
	}
	if exists(kept) || !exists(own) {
		t.Errorf("image left: %v, other file left: %v", exists(kept), exists(own))
	}
	if err := w.Run(t.Context(), []string{"--config", w.config}); err == nil || !strings.Contains(err.Error(), "mkfs.vfat") {
		t.Errorf("missing tool: err = %v", err)
	}
}

func TestConflictingImageOptions(t *testing.T) {
	for want, args := range map[string][]string{
		"choose one":      {"--image", "a.img", "--os", "lite-arm64"},
		"needs --os":      {"--os-version", "2026-12-24"},
		"--dry-run":       {"--clear-cache", "--dry-run"},
		"--image":         {"--os", "lite-arm64", "--sha256", "00"},
		"lite-arm64":      {"--os", "tiny"},
		"too old":         {"--os", "lite-arm64", "--os-version", "2024-01-01"},
		"cannot look up ": {"--os", "lite-arm64"},
	} {
		w := newWorld(t)
		err := w.Run(t.Context(), append([]string{"--config", w.config, "--confirm", "sde"}, args...))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want it to mention %q", args, err, want)
		}
		if w.wrote() {
			t.Errorf("%q: privileged commands ran", args)
		}
	}
}

func (w *world) edit(t *testing.T, old, new string) {
	t.Helper()
	raw, err := os.ReadFile(w.config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), old) {
		t.Fatalf("%q is not in the config", old)
	}
	if err := os.WriteFile(w.config, []byte(strings.Replace(string(raw), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *world) wrote() bool {
	return slices.ContainsFunc(w.runner.ran, func(l string) bool {
		return strings.HasPrefix(l, "sudo ") && l != "sudo -v"
	})
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestConfigRun(t *testing.T) {
	w := newWorld(t)
	if err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"}); err != nil {
		t.Fatal(err)
	}
	signIn := slices.Index(w.runner.ran, "sudo -v")
	first := slices.IndexFunc(w.runner.ran, func(l string) bool { return strings.HasPrefix(l, "sudo ") && l != "sudo -v" })
	if signIn < 0 || first < signIn {
		t.Errorf("sudo sign-in at %d, first privileged command at %d", signIn, first)
	}
	if !exists(filepath.Join(w.home, ".ssh/rpi_mypi")) {
		t.Error("no SSH key was created")
	}
	raw, _ := os.ReadFile(filepath.Join(w.home, ".ssh/config"))
	if !strings.Contains(string(raw), "Host mypi") {
		t.Errorf("ssh config = %q", raw)
	}
	if !strings.Contains(w.out.String(), "ssh mypi") {
		t.Errorf("output does not say how to connect:\n%s", w.out)
	}
}

func TestUSBInstructions(t *testing.T) {
	w := newWorld(t)
	w.edit(t, `hostname = "mypi"`, "hostname = \"mypi\"\nmodel = \"zero2w\"\n[usb]\nssh = true")
	if err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ssh mypi-usb", "nearest the HDMI", "rpi-usb-gadget/releases"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, w.out)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(w.home, ".ssh/config"))
	if !strings.Contains(string(raw), "Host mypi-usb") {
		t.Errorf("ssh config = %q", raw)
	}
}

func TestNoUSBInstructionsWhenOff(t *testing.T) {
	w := newWorld(t)
	if err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.out.String(), "-usb") {
		t.Errorf("mentions USB:\n%s", w.out)
	}
}

func TestFiveGHzWarningBeforeErasing(t *testing.T) {
	w := newWorld(t)
	w.edit(t, `ssid = "net"`, `ssid = "Home 5G"`)
	w.edit(t, `hostname = "mypi"`, "hostname = \"mypi\"\nmodel = \"zero2w\"")
	if err := w.Run(t.Context(), []string{"--config", w.config, "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.out.String(), "2.4 GHz") {
		t.Errorf("no warning:\n%s", w.out)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	w := newWorld(t)
	if err := w.Run(t.Context(), []string{"--config", w.config, "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if len(w.runner.ran) != 0 {
		t.Errorf("ran %q", w.runner.ran)
	}
	if exists(filepath.Join(w.home, ".ssh")) {
		t.Error("created SSH files")
	}
	if !strings.Contains(w.out.String(), "sfdisk") {
		t.Errorf("commands not shown:\n%s", w.out)
	}
}

func TestRefusals(t *testing.T) {
	confirm := []string{"--confirm", "sde"}
	for name, tc := range map[string]struct {
		change func(*testing.T, *world)
		args   []string
		want   string
	}{
		"no confirmation":       {nil, nil, "--confirm"},
		"wrong confirmation":    {nil, []string{"--confirm", "sdd"}, "sdd"},
		"the system disk":       {func(t *testing.T, w *world) { w.edit(t, `"sde"`, `"sdd"`) }, []string{"--confirm", "sdd"}, "not a USB"},
		"unknown device":        {func(t *testing.T, w *world) { w.edit(t, `"sde"`, `"sdz"`) }, confirm, "/dev/sde"},
		"erase not chosen":      {func(t *testing.T, w *world) { w.edit(t, `erase = "quick"`, "") }, confirm, "erase"},
		"unverifiable image":    {func(t *testing.T, w *world) { w.edit(t, "sha256", "# sha256") }, confirm, "--skip-checksum"},
		"missing password":      {func(_ *testing.T, w *world) { delete(w.env, "RPI_USER_PASSWORD") }, confirm, "RPI_USER_PASSWORD"},
		"missing Wi-Fi secret":  {func(_ *testing.T, w *world) { delete(w.env, "RPI_WIFI_PASSWORD") }, confirm, "RPI_WIFI_PASSWORD"},
		"started with sudo":     {func(_ *testing.T, w *world) { w.env["SUDO_USER"] = "me" }, confirm, "without sudo"},
		"questions, no console": {func(_ *testing.T, w *world) { w.config = "" }, nil, "--config"},
		"broken key pair": {func(t *testing.T, w *world) {
			dir := filepath.Join(w.home, ".ssh")
			if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "rpi_mypi"), nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}, confirm, ".pub"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if tc.change != nil {
				tc.change(t, w)
			}
			args := tc.args
			if w.config != "" {
				args = append([]string{"--config", w.config}, args...)
			}
			err := w.Run(t.Context(), args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
			if w.wrote() {
				t.Errorf("privileged commands ran: %q", w.runner.ran)
			}
		})
	}
}

func TestTypedConfirmation(t *testing.T) {
	for typed, ok := range map[string]bool{"sde\n": true, "yes\n": false, "": false} {
		w := newWorld(t)
		w.Terminal, w.Plain = true, true
		w.In = strings.NewReader(typed)
		err := w.Run(t.Context(), []string{"--config", w.config})
		if (err == nil) != ok || w.wrote() != ok {
			t.Errorf("typed %q: err = %v, wrote = %v", typed, err, w.wrote())
		}
		if !strings.Contains(w.out.String(), "RW310") {
			t.Error("asked without showing what will be erased")
		}
	}
}

func TestPasswordsAreAskedForOnATerminal(t *testing.T) {
	w := newWorld(t)
	w.env = nil
	w.Terminal, w.Plain = true, true
	var asked []string
	w.ReadPassword = func(prompt string) (string, error) { asked = append(asked, prompt); return "password1", nil }
	if err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Errorf("asked %q, want the user and Wi-Fi passwords", asked)
	}
}

func TestSwappedCardIsNotWritten(t *testing.T) {
	w := newWorld(t)
	calls := 0
	w.Disks = func(context.Context) ([]device.Disk, error) {
		calls++
		disks := slices.Clone(w.disks)
		if calls > 1 {
			disks[1].Size /= 2
		}
		return disks, nil
	}
	err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"})
	if err == nil || w.wrote() {
		t.Errorf("err = %v, wrote = %v", err, w.wrote())
	}
}

func TestFailureLeavesSSHConfigAlone(t *testing.T) {
	w := newWorld(t)
	w.runner.fail = "sfdisk"
	if err := w.Run(t.Context(), []string{"--config", w.config, "--confirm", "sde"}); err == nil {
		t.Fatal("no error")
	}
	if exists(filepath.Join(w.home, ".ssh/config")) {
		t.Error("added a host entry for a card that does not work")
	}
}

func TestFormatOnly(t *testing.T) {
	w := newWorld(t)
	w.env = nil // needs no passwords
	if err := w.Run(t.Context(), []string{"--config", w.config, "--format-only", "--confirm", "sde"}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(w.runner.ran, "\n")
	if !strings.Contains(all, "mkfs.vfat") || strings.Contains(all, "of=") {
		t.Errorf("ran:\n%s", all)
	}
	if exists(filepath.Join(w.home, ".ssh")) {
		t.Error("created an SSH key")
	}
}

func TestNoCardExplainsWhy(t *testing.T) {
	w := newWorld(t)
	w.disks = w.disks[:1]
	w.Terminal = true
	w.env["WSL_DISTRO_NAME"] = "Ubuntu"
	err := w.Run(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "/dev/sdd: not a USB") || !strings.Contains(err.Error(), "usbipd") {
		t.Errorf("err = %v", err)
	}
}

func TestFindImages(t *testing.T) {
	w := newWorld(t)
	downloads := filepath.Join(w.home, "Downloads")
	os.MkdirAll(downloads, 0o700)
	os.WriteFile(filepath.Join(downloads, "os.img.xz"), nil, 0o600)
	os.WriteFile(filepath.Join(downloads, "photo.jpg"), nil, 0o600)
	got := w.findImages()
	if len(got) != 2 || filepath.Base(got[0]) != "custom.img" || filepath.Base(got[1]) != "os.img.xz" {
		t.Errorf("images = %q", got)
	}
}
