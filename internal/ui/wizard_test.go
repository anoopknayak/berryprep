package ui

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/pi"
)

const gib = int64(1) << 30

var (
	card = device.Disk{Name: "sde", Path: "/dev/sde", Vendor: "Lexar", Model: "RW310", Size: 31914983424,
		TableType: "dos", Partitions: []device.Partition{{Path: "/dev/sde1", FSType: "vfat", Label: "bootfs", Size: gib / 4}}}
	blank = device.Disk{Name: "sdg", Path: "/dev/sdg", Vendor: "Acme", Model: "Reader", Size: 64 * gib}
	table = layout.Table{DiskID: 1, Boot: layout.Extent{Start: 16384, Sectors: 1048576}, Root: layout.Extent{Start: 1064960, Sectors: 5029888}}
)

// driver feeds messages to a model the way Bubble Tea would.
type driver struct {
	t    *testing.T
	m    tea.Model
	quit bool
	slow chan tea.Msg // results of lookups that did not return at once
}

// deliver waits for a slow lookup and passes its result on.
func (d *driver) deliver() {
	d.t.Helper()
	select {
	case msg := <-d.slow:
		d.send(msg)
	case <-time.After(5 * time.Second):
		d.t.Fatal("no lookup returned")
	}
}

func (d *driver) send(msg tea.Msg) {
	d.t.Helper()
	var cmd tea.Cmd
	d.m, cmd = d.m.Update(msg)
	d.run(cmd)
}

func (d *driver) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-result:
	case <-time.After(20 * time.Millisecond):
		// A lookup, or a timer such as the cursor blinking.
		go func() {
			if msg, ok := (<-result).(lookedUp); ok {
				d.slow <- msg
			}
		}()
		return
	}
	if msg == nil {
		return
	}
	if _, ok := msg.(tea.QuitMsg); ok {
		d.quit = true
		return
	}
	// Batches and sequences are both slices of commands.
	if v := reflect.ValueOf(msg); v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeFor[tea.Cmd]() {
		for i := range v.Len() {
			d.run(v.Index(i).Interface().(tea.Cmd))
		}
		return
	}
	d.send(msg)
}

// keys presses each argument: a key name in <>, anything else is typed.
func (d *driver) keys(keys ...string) {
	d.t.Helper()
	special := map[string]tea.KeyPressMsg{
		"<enter>": {Code: tea.KeyEnter}, "<esc>": {Code: tea.KeyEscape}, "<tab>": {Code: tea.KeyTab},
		"<left>": {Code: tea.KeyLeft}, "<right>": {Code: tea.KeyRight}, "<up>": {Code: tea.KeyUp}, "<down>": {Code: tea.KeyDown},
		"<ctrl+c>": {Code: 'c', Mod: tea.ModCtrl}, "<ctrl+u>": {Code: 'u', Mod: tea.ModCtrl},
	}
	for _, k := range keys {
		if msg, ok := special[k]; ok {
			d.send(msg)
			continue
		}
		for _, r := range k {
			d.send(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
}

var styling = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// screen is what can be read, without colours.
func (d *driver) screen() string { return styling.ReplaceAllString(d.m.View().Content, "") }

func (d *driver) sees(texts ...string) {
	d.t.Helper()
	view := d.screen()
	for _, text := range texts {
		if !strings.Contains(view, text) {
			d.t.Errorf("%q is not on screen:\n%s", text, view)
		}
	}
}

func (d *driver) lacks(texts ...string) {
	d.t.Helper()
	view := d.screen()
	for _, text := range texts {
		if strings.Contains(view, text) {
			d.t.Errorf("%q is on screen:\n%s", text, view)
		}
	}
}

func start(t *testing.T, change func(*Env, *config.Settings)) (*driver, *Wizard) {
	t.Helper()
	env := Env{
		Disks: []device.Disk{card, blank}, Images: []string{"/img/os.img.xz"}, Home: "/home/me",
		Inspect:   func(string) (layout.Table, error) { return table, nil },
		KeyExists: func(string) (bool, error) { return false, nil },
	}
	s := config.Settings{Hostname: "raspberrypi", User: "me", Timezone: "UTC", AddHost: true}
	if change != nil {
		change(&env, &s)
	}
	w := NewWizard(env, s)
	d := &driver{t: t, m: w, slow: make(chan tea.Msg, 1)}
	d.run(w.Init())
	d.send(tea.WindowSizeMsg{Width: 90, Height: 40})
	return d, w
}

var (
	// piKeys accepts the first model, and its USB suggestion.
	piKeys = []string{"<enter>", "<enter>"}
	// cardKeys accepts the first card, a quick erase and the partitions.
	cardKeys = []string{"<enter>", "<enter>", "<enter>"}
	wifiKeys = []string{"y", "Home Net", "<enter>", "s3cretwifi", "<enter>", "US", "<enter>", "<enter>"}
	hostKeys = []string{"<ctrl+u>", "mypi", "<enter>", "<enter>", "<enter>", "pw", "<enter>", "pw", "<enter>",
		"<enter>", "<enter>", "<enter>"}
)

func TestCompleteRun(t *testing.T) {
	d, w := start(t, nil)
	d.sees("Which Raspberry Pi")
	d.keys(piKeys...)
	d.sees("Lexar RW310", "29.7 GiB")
	d.keys("<enter>") // device
	d.sees("bootfs", "Quick")
	d.keys("<enter>") // quick erase
	d.sees("root 12.0 GiB", "home 17.2 GiB")
	d.keys("<enter>") // partitions
	d.keys(wifiKeys...)
	d.keys(hostKeys...)
	d.sees("mypi", "Home Net", "/dev/sde", "12.0 GiB", "rpi_mypi")
	if view := d.m.View().Content; strings.Contains(view, "s3cretwifi") {
		t.Error("the summary shows the Wi-Fi password")
	}
	if w.Confirmed() {
		t.Fatal("confirmed before the device name was typed")
	}
	d.keys("sde", "<enter>")
	if !w.Confirmed() || !d.quit {
		t.Fatalf("not confirmed:\n%s", d.m.View().Content)
	}

	s := w.Settings()
	if w.Disk().Path != "/dev/sde" || s.Image != "/img/os.img.xz" || s.Erase != config.EraseQuick {
		t.Errorf("disk %q, image %q, erase %q", w.Disk().Path, s.Image, s.Erase)
	}
	if *s.Layout != (layout.Choice{SeparateHome: true, Root: 12 * gib}) {
		t.Errorf("layout = %+v", *s.Layout)
	}
	if s.Hostname != "mypi" || s.User != "me" || s.UserPassword != "pw" {
		t.Errorf("host = %q, user = %q, password = %q", s.Hostname, s.User, s.UserPassword)
	}
	if s.Wifi == nil || s.Wifi.SSID != "Home Net" || s.Wifi.Password != "s3cretwifi" || s.Wifi.Country != "US" {
		t.Errorf("wifi = %+v", s.Wifi)
	}
	if err := s.Validate(); err != nil {
		t.Errorf("the wizard produced invalid settings: %v", err)
	}
}

func TestWrongConfirmationDoesNotStart(t *testing.T) {
	d, w := start(t, nil)
	d.keys(piKeys...)
	d.keys(cardKeys...)
	d.keys(wifiKeys...)
	d.keys(hostKeys...)
	for _, wrong := range []string{"", "yes", "sdd"} {
		d.keys("<ctrl+u>", wrong, "<enter>")
		if w.Confirmed() || d.quit {
			t.Fatalf("%q was accepted", wrong)
		}
	}
}

func TestBackKeepsAnswers(t *testing.T) {
	d, _ := start(t, nil)
	d.keys(piKeys...)
	d.keys("<enter>", "<enter>")
	d.keys("<right>", "<right>", "<enter>") // root 14 GiB
	d.keys("y", "Home Net")
	d.keys("<esc>")
	d.sees("root 14.0 GiB")
	d.keys("<enter>", "<enter>")
	d.sees("Home Net")
	d.keys("<esc>", "<esc>", "<esc>")
	d.sees("Lexar RW310", "Acme Reader")
}

func TestCtrlCCancelsOnEveryScreen(t *testing.T) {
	for screens := range 7 {
		d, w := start(t, nil)
		path := [][]string{piKeys, {"<enter>"}, {"<enter>"}, {"<enter>"}, wifiKeys, hostKeys}
		for _, keys := range path[:screens] {
			d.keys(keys...)
		}
		d.keys("<ctrl+c>")
		if !d.quit || w.Confirmed() {
			t.Errorf("after %d screens: quit = %v, confirmed = %v", screens, d.quit, w.Confirmed())
		}
	}
}

func TestBlankCardSkipsTheEraseQuestion(t *testing.T) {
	d, _ := start(t, func(e *Env, _ *config.Settings) { e.Disks = []device.Disk{blank} })
	d.keys(piKeys...)
	d.keys("<enter>")
	d.sees("Partition layout", "Acme Reader")
}

func TestWifiCanBeSkipped(t *testing.T) {
	d, w := start(t, nil)
	d.keys(piKeys...)
	d.keys(cardKeys...)
	d.keys("n") // no Wi-Fi
	d.keys(hostKeys...)
	d.sees("Ethernet only")
	d.keys("sde", "<enter>")
	if !w.Confirmed() || w.Settings().Wifi != nil {
		t.Errorf("confirmed = %v, wifi = %+v", w.Confirmed(), w.Settings().Wifi)
	}
}

// pick moves down the list to the given model.
func pick(t *testing.T, d *driver, id string) {
	t.Helper()
	for _, m := range pi.Models {
		if m.ID == id {
			d.keys("<enter>")
			return
		}
		d.keys("<down>")
	}
	t.Fatalf("no model %q", id)
}

func TestZeroSuggestsUSB(t *testing.T) {
	d, w := start(t, nil)
	pick(t, d, "zero2w")
	d.sees("SSH over a USB cable", "HDMI connector, not PWR IN")
	d.keys("<enter>") // keep the suggestion
	d.keys(cardKeys...)
	d.sees("2.4 GHz")
	d.keys("y", "Home 5G", "<enter>", "s3cretwifi", "<enter>", "US", "<enter>", "<enter>")
	d.keys(hostKeys...)
	d.sees("Raspberry Pi Zero 2 W", "10.12.194.1", "may be a 5 GHz network")
	d.keys("sde", "<enter>")
	if s := w.Settings(); !w.Confirmed() || !s.USBSSH || s.Model != "zero2w" {
		t.Errorf("confirmed = %v, usb = %v, model = %q", w.Confirmed(), s.USBSSH, s.Model)
	}
}

func TestUSBCanBeDeclinedAndStaysDeclined(t *testing.T) {
	d, w := start(t, nil)
	pick(t, d, "zero2w")
	d.keys("n")
	d.keys("<esc>", "<enter>", "<enter>") // back, same model, same answer
	if w.Settings().USBSSH {
		t.Error("USB SSH came back on")
	}
}

func TestUSBIsNotOfferedWithoutASuitablePort(t *testing.T) {
	d, w := start(t, nil)
	pick(t, d, "3b")
	d.sees("Which card?")
	if w.Settings().USBSSH {
		t.Error("USB SSH on for a Pi 3B")
	}
}

func TestImageThatCannotBootIsStopped(t *testing.T) {
	d, _ := start(t, func(e *Env, _ *config.Settings) { e.Images = []string{"/img/raspios-trixie-arm64-lite.img.xz"} })
	pick(t, d, "zerow")
	d.sees("Which Raspberry Pi", "armhf")
}

func TestSingleImageIsNotAskedFor(t *testing.T) {
	d, w := start(t, nil)
	d.lacks("Image", "Version")
	d.keys(piKeys...)
	d.sees("Which card?")
	d.keys("<esc>")
	d.sees("Which Raspberry Pi")
	if got := w.Settings().Image; got != "/img/os.img.xz" {
		t.Errorf("image = %q", got)
	}
}

// online offers every official edition with the given versions, newest first.
func online(versions ...string) func(*Env, *config.Settings) {
	return func(e *Env, _ *config.Settings) {
		e.Images = nil
		for _, edition := range catalog.Editions {
			e.Listings = append(e.Listings, catalog.Listing{Edition: edition, Versions: versions})
		}
		e.Resolve = func(edition, version string) (string, layout.Table, error) {
			return cached(edition, version), table, nil
		}
		e.Cached = func(string, string) bool { return false }
	}
}

func cached(edition, version string) string { return "/cache/" + version + "-" + edition + ".img.xz" }

var sevenVersions = []string{"2026-12-24", "2026-10-01", "2026-08-01", "2026-06-01", "2026-04-01", "2026-02-01", "2025-11-24"}

func TestDefaultIsTheNewestLite64Bit(t *testing.T) {
	lookups := 0
	d, w := start(t, func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		resolve := e.Resolve
		e.Resolve = func(edition, version string) (string, layout.Table, error) {
			lookups++
			return resolve(edition, version)
		}
		e.Cached = func(edition, version string) bool { return edition == "lite-arm64" && version == "2026-10-01" }
		e.Download = func(image string) string { return "500 MiB to " + image }
	})
	d.keys(piKeys...)
	d.sees("Which operating system?", "Lite (64-bit)", "Full (32-bit)")
	d.keys("<enter>")
	if lookups != 0 {
		t.Error("looked up an image before a version was chosen")
	}
	d.sees("Which version?", "2026-12-24 · latest", "2026-10-01 · downloaded", "2026-04-01", "Show older versions…")
	d.lacks("2026-02-01")
	d.keys("<enter>")
	d.sees("Which card?")
	d.keys("<esc>", "<enter>") // the same version again
	if lookups != 1 {
		t.Errorf("%d lookups for one version, want 1", lookups)
	}
	want := cached("lite-arm64", "2026-12-24")
	if got := w.Settings().Image; got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
	d.keys(cardKeys...)
	d.keys(wifiKeys...)
	d.keys(hostKeys...)
	d.sees("Download    500 MiB to " + want)
	d.keys("sde", "<enter>")
	if !w.Confirmed() {
		t.Errorf("not confirmed:\n%s", d.m.View().Content)
	}
}

func TestSummaryLeavesOutTheDownloadIfThereIsNone(t *testing.T) {
	env := Env{KeyExists: func(string) (bool, error) { return false, nil }, Download: func(string) string { return "" }}
	if got := Summary(env, card, table, config.Settings{Image: "os.img", Layout: &layout.Choice{}}); strings.Contains(got, "Download") {
		t.Errorf("summary:\n%s", got)
	}
}

func TestZeroWIsOnlyOffered32Bit(t *testing.T) {
	d, w := start(t, online(sevenVersions...))
	pick(t, d, "zerow")
	d.keys("<enter>") // USB
	d.sees("Lite (32-bit)", "Desktop (32-bit)", "Full (32-bit)")
	d.lacks("64-bit")
	d.keys("<enter>", "<enter>")
	if got, want := w.Settings().Image, cached("lite-armhf", "2026-12-24"); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
}

func TestModelWithNothingToOfferIsStopped(t *testing.T) {
	d, _ := start(t, func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		e.Listings = e.Listings[:4]
		e.Listings[3].Versions = nil // 32-bit, but without a usable release
	})
	pick(t, d, "zerow")
	d.sees("Which Raspberry Pi", "--image")
}

func TestOlderVersions(t *testing.T) {
	d, w := start(t, online(sevenVersions...))
	d.keys(piKeys...)
	d.keys("<enter>")
	d.keys("<down>", "<down>", "<down>", "<down>", "<down>", "<enter>")
	d.sees("Which version?", "2026-12-24 · latest", "> 2026-02-01", "2025-11-24")
	d.lacks("Show older")
	d.keys("<down>", "<enter>")
	d.sees("Which card?")
	if got, want := w.Settings().Image, cached("lite-arm64", "2025-11-24"); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
	d.keys("<esc>")
	d.sees("> 2025-11-24")
	d.keys("<esc>", "<enter>") // the same edition keeps the answer
	d.sees("> 2025-11-24")
	d.keys("<esc>", "<down>", "<enter>") // another edition does not
	d.sees("> 2026-12-24", "Show older versions…")
	d.lacks("2025-11-24")
}

func TestLongVersionListScrolls(t *testing.T) {
	var versions []string
	for day := 30; day > 0; day-- {
		versions = append(versions, fmt.Sprintf("2026-06-%02d", day))
	}
	d, w := start(t, online(versions...))
	d.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	d.keys(piKeys...)
	d.keys("<enter>", "<up>", "<enter>") // up wraps around to the last option
	for range 24 {
		d.keys("<down>")
	}
	d.sees("Which version?", "> 2026-06-01")
	if lines := strings.Count(d.m.View().Content, "\n") + 1; lines > 24 {
		t.Errorf("%d lines do not fit in 24", lines)
	}
	d.keys("<enter>", "<esc>")
	d.sees("> 2026-06-01")
	if got, want := w.Settings().Image, cached("lite-arm64", "2026-06-01"); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
}

func TestLocalFileSkipsTheVersion(t *testing.T) {
	small := layout.Table{DiskID: 2, Boot: table.Boot, Root: layout.Extent{Start: table.Root.Start, Sectors: 4 << 20}}
	d, w := start(t, func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		e.Images = []string{"/img/mine-arm64.img"}
		e.Inspect = func(string) (layout.Table, error) { return small, nil }
	})
	d.keys(piKeys...)
	d.keys("<enter>", "<enter>", "<enter>", "<enter>") // edition, version, card, erase
	d.keys("w")
	d.sees("w separate home")
	d.keys("<esc>", "<esc>", "<esc>", "<esc>")
	d.sees("File: mine-arm64.img")
	d.keys("<up>", "<enter>") // the last option
	d.sees("Which card?")
	d.lacks("Version")
	d.keys("<enter>", "<enter>")
	d.sees("resize root") // set up again for the other image
	if got := w.Settings().Image; got != "/img/mine-arm64.img" || w.table != small {
		t.Errorf("image = %q, table = %+v", got, w.table)
	}
	d.keys("<esc>", "<esc>", "<esc>", "<up>", "<down>", "<down>", "<enter>", "<enter>") // back to the first edition
	d.sees("Which card?")
	if got, want := w.Settings().Image, cached("lite-arm64", "2026-12-24"); got != want || w.table != table {
		t.Errorf("image = %q, want %q; table = %+v", got, want, w.table)
	}
}

func TestLocalFileMustSuitTheModel(t *testing.T) {
	d, _ := start(t, func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		e.Images = []string{"/img/mine-arm64.img"}
	})
	pick(t, d, "zerow")
	d.keys("<enter>", "<up>", "<enter>")
	d.sees("Which operating system?", "cannot run this 64-bit image")
}

func TestChangingTheModelChangesTheEdition(t *testing.T) {
	d, w := start(t, online(sevenVersions...))
	d.keys(piKeys...)
	d.keys("<down>", "<enter>", "<down>", "<enter>") // the second newest 64-bit desktop
	d.sees("Which card?")
	d.keys("<esc>", "<esc>", "<esc>")
	pick(t, d, "zerow")
	d.keys("<enter>") // USB
	d.sees("> Raspberry Pi OS Lite (32-bit)")
	d.keys("<enter>")
	d.sees("> 2026-12-24 · latest")
	d.keys("<enter>")
	d.sees("Which card?")
	if got, want := w.Settings().Image, cached("lite-armhf", "2026-12-24"); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
}

// slowLookup is online, but lookups only return once release is closed.
func slowLookup(release chan struct{}) func(*Env, *config.Settings) {
	return func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		resolve := e.Resolve
		e.Resolve = func(edition, version string) (string, layout.Table, error) {
			<-release
			return resolve(edition, version)
		}
	}
}

func TestCtrlCQuitsDuringALookup(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	d, w := start(t, slowLookup(release))
	d.keys(piKeys...)
	d.keys("<enter>", "<enter>")
	d.sees("Looking up 2026-12-24…", "ctrl+c quit")
	d.keys("<ctrl+c>")
	if !d.quit || w.Confirmed() {
		t.Errorf("quit = %v, confirmed = %v", d.quit, w.Confirmed())
	}
}

func TestOtherKeysAreDroppedDuringALookup(t *testing.T) {
	release := make(chan struct{})
	d, w := start(t, slowLookup(release))
	d.keys(piKeys...)
	d.keys("<enter>", "<down>", "<enter>")
	d.keys("<enter>", "<esc>", "<down>", "<enter>")
	d.sees("Looking up 2026-10-01…")
	d.lacks("esc previous screen")
	close(release)
	d.deliver()
	d.sees("Which card?", "> /dev/sde")
	if got, want := w.Settings().Image, cached("lite-arm64", "2026-10-01"); got != want {
		t.Errorf("image = %q, want %q", got, want)
	}
}

func TestFailedLookupReturnsToTheVersionScreen(t *testing.T) {
	offline, lookups := true, 0
	d, w := start(t, func(e *Env, s *config.Settings) {
		online(sevenVersions...)(e, s)
		resolve := e.Resolve
		e.Resolve = func(edition, version string) (string, layout.Table, error) {
			lookups++
			if offline {
				return "", layout.Table{}, errors.New("the server did not answer")
			}
			return resolve(edition, version)
		}
	})
	d.keys(piKeys...)
	d.keys("<enter>", "<down>", "<enter>")
	d.sees("Which version?", "the server did not answer", "> 2026-10-01")
	d.keys("<esc>", "<enter>")
	d.lacks("the server did not answer")
	offline = false
	d.keys("<enter>")
	d.sees("Which card?")
	if got, want := w.Settings().Image, cached("lite-arm64", "2026-10-01"); got != want || lookups != 2 {
		t.Errorf("image = %q, want %q; %d lookups, want 2", got, want, lookups)
	}
}

func TestSingleFileIsShownWithTheReasonForNoVersions(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) { e.ListingNote = "Official images are missing: no connection." })
	d.keys(piKeys...)
	d.sees("Which operating system?", "no connection", "> File: os.img.xz")
	d.keys("<enter>")
	d.sees("Which card?")
	if got := w.Settings().Image; got != "/img/os.img.xz" {
		t.Errorf("image = %q", got)
	}
}

func TestOfflineOffersOnlyFiles(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) {
		e.Images = []string{"/img/a.img.xz", "/img/b.img.xz"}
		e.ListingNote = "Official images are missing: no connection."
	})
	d.keys(piKeys...)
	d.sees("no connection", "File: a.img.xz", "File: b.img.xz")
	d.lacks("Version", "Raspberry Pi OS")
	d.keys("<enter>")
	d.sees("Which card?")
	if got := w.Settings().Image; got != "/img/a.img.xz" {
		t.Errorf("image = %q", got)
	}
}

func TestPasswordsMustMatch(t *testing.T) {
	d, _ := start(t, nil)
	d.keys(piKeys...)
	d.keys(cardKeys...)
	d.keys("n", "<enter>", "<enter>", "<enter>", "right", "<enter>", "wrong", "<enter>")
	d.sees("do not match")
}

func TestBrokenKeyPairIsReportedAtTheHostname(t *testing.T) {
	d, _ := start(t, func(e *Env, _ *config.Settings) {
		e.KeyExists = func(string) (bool, error) { return false, errors.New("exists without its .pub file") }
	})
	d.keys(piKeys...)
	d.keys(cardKeys...)
	d.keys("n", "<enter>")
	d.sees("without its .pub")
}

func TestExistingKeySkipsThePassphrase(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) {
		e.KeyExists = func(string) (bool, error) { return true, nil }
	})
	d.keys(piKeys...)
	d.keys(cardKeys...)
	d.keys("n", "<enter>", "<enter>", "<enter>", "pw", "<enter>", "pw", "<enter>", "<enter>")
	d.sees("existing key")
	d.keys("sde", "<enter>")
	if !w.Confirmed() {
		t.Errorf("not confirmed:\n%s", d.m.View().Content)
	}
}

func TestSeveralImagesAreOffered(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) {
		e.Images = []string{"/img/a.img.xz", "/img/b.img.xz"}
		e.Inspect = func(p string) (layout.Table, error) {
			if strings.HasSuffix(p, "a.img.xz") {
				return layout.Table{}, errors.New("not a Raspberry Pi OS image")
			}
			return table, nil
		}
	})
	d.keys(piKeys...)
	d.sees("a.img.xz", "b.img.xz")
	d.keys("<enter>")
	d.sees("not a Raspberry Pi OS image")
	d.keys("<down>", "<enter>")
	d.sees("Lexar RW310")
	if got := w.Settings().Image; got != "/img/b.img.xz" {
		t.Errorf("image = %q", got)
	}
}

func TestFormatOnlyAsksJustForTheCard(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) { e.FormatOnly, e.Images = true, nil })
	d.sees("Which card?")
	d.lacks("Image", "Version", "Partitions")
	d.keys("<enter>", "<down>", "<enter>") // card, full erase
	d.sees("FAT32")
	d.keys("sde", "<enter>")
	if !w.Confirmed() || w.Settings().Erase != config.EraseFull {
		t.Errorf("confirmed = %v, erase = %q", w.Confirmed(), w.Settings().Erase)
	}
}

func TestPartitionScreen(t *testing.T) {
	open := func(size int64) *partitions {
		p := newPartitions("card", table, size, layout.Default(table, size))
		return &p
	}
	press := func(p *partitions, keys ...string) {
		for _, k := range keys {
			p.key(k)
		}
	}
	t.Run("root stays in range", func(t *testing.T) {
		p := open(card.Size)
		low, high, _ := layout.RootRange(table, card.Size)
		for range 100 {
			press(p, "right")
		}
		if p.choice.Root != high {
			t.Errorf("largest root = %d, want %d", p.choice.Root, high)
		}
		press(p, "left")
		if p.choice.Root%gib != 0 {
			t.Errorf("root = %d, want whole GiB again", p.choice.Root)
		}
		for range 100 {
			press(p, "left")
		}
		if p.choice.Root != low {
			t.Errorf("smallest root = %d, want %d", p.choice.Root, low)
		}
	})
	t.Run("whole card toggles back to the same split", func(t *testing.T) {
		p := open(card.Size)
		press(p, "right", "w")
		if p.choice.SeparateHome || !strings.Contains(p.view(80), "root 29.2 GiB") {
			t.Errorf("choice = %+v\n%s", p.choice, p.view(80))
		}
		press(p, "w")
		if p.choice != (layout.Choice{SeparateHome: true, Root: 13 * gib}) {
			t.Errorf("choice = %+v", p.choice)
		}
	})
	t.Run("home can leave free space", func(t *testing.T) {
		p := open(card.Size)
		press(p, "[")
		if p.choice.Home != 17*gib {
			t.Errorf("home = %d", p.choice.Home)
		}
		press(p, "[")
		if !strings.Contains(p.view(80), "free 1.2 GiB") {
			t.Errorf("free space not shown:\n%s", p.view(80))
		}
		press(p, "]", "]")
		if p.choice.Home != 0 {
			t.Errorf("home = %d, want the rest again", p.choice.Home)
		}
	})
	t.Run("growing root never breaks the layout", func(t *testing.T) {
		p := open(card.Size)
		press(p, "[")
		for range 30 {
			press(p, "right")
			if _, err := layout.New(table, card.Size, p.choice); err != nil {
				t.Fatalf("%+v: %v", p.choice, err)
			}
		}
	})
	t.Run("small card has no split", func(t *testing.T) {
		p := open(8 * gib)
		press(p, "w", "right", "[")
		if p.choice != (layout.Choice{}) {
			t.Errorf("choice = %+v", p.choice)
		}
	})
}
