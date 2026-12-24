package ui

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/rpi-provision/internal/config"
	"github.com/anoopknayak/rpi-provision/internal/device"
	"github.com/anoopknayak/rpi-provision/internal/layout"
	"github.com/anoopknayak/rpi-provision/internal/pi"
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
		return // a timer such as the cursor blinking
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

func (d *driver) sees(texts ...string) {
	d.t.Helper()
	view := d.m.View().Content
	for _, text := range texts {
		if !strings.Contains(view, text) {
			d.t.Errorf("%q is not on screen:\n%s", text, view)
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
	d := &driver{t: t, m: w}
	d.run(w.Init())
	d.send(tea.WindowSizeMsg{Width: 90, Height: 40})
	return d, w
}

// piKeys accepts the first model, and its USB suggestion.
var piKeys = []string{"<enter>", "<enter>"}

var (
	wifiKeys = []string{"y", "Home Net", "<enter>", "s3cretwifi", "<enter>", "US", "<enter>", "<enter>"}
	hostKeys = []string{"<ctrl+u>", "mypi", "<enter>", "<enter>", "<enter>", "pw", "<enter>", "pw", "<enter>",
		"<enter>", "<enter>", "<enter>"}
)

func TestCompleteRun(t *testing.T) {
	d, w := start(t, nil)
	d.sees("Lexar RW310", "29.7 GiB")
	d.keys("<enter>") // device
	d.sees("bootfs", "Quick")
	d.keys("<enter>") // quick erase
	d.sees("root 12.0 GiB", "home 17.2 GiB")
	d.keys("<enter>") // partitions
	d.keys(piKeys...)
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
	d.keys("<enter>", "<enter>", "<enter>")
	d.keys(piKeys...)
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
	d.keys("<enter>", "<enter>")
	d.keys("<right>", "<right>", "<enter>") // root 14 GiB
	d.keys(piKeys...)
	d.keys("y", "Home Net")
	d.keys("<esc>", "<esc>")
	d.sees("root 14.0 GiB")
	d.keys("<enter>")
	d.keys(piKeys...)
	d.keys("<enter>")
	d.sees("Home Net")
	d.keys("<esc>", "<esc>", "<esc>", "<esc>")
	d.sees("Lexar RW310", "Acme Reader")
}

func TestCtrlCCancelsOnEveryScreen(t *testing.T) {
	for screens := range 7 {
		d, w := start(t, nil)
		path := [][]string{{"<enter>"}, {"<enter>"}, {"<enter>"}, piKeys, wifiKeys, hostKeys}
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
	d.keys("<enter>")
	d.sees("Partition layout", "Acme Reader")
}

func TestWifiCanBeSkipped(t *testing.T) {
	d, w := start(t, nil)
	d.keys("<enter>", "<enter>", "<enter>")
	d.keys(piKeys...)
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
	d.keys("<enter>", "<enter>", "<enter>")
	pick(t, d, "zero2w")
	d.sees("SSH over a USB cable", "HDMI connector, not PWR IN")
	d.keys("<enter>") // keep the suggestion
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
	d.keys("<enter>", "<enter>", "<enter>")
	pick(t, d, "zero2w")
	d.keys("n")
	d.keys("<esc>", "<enter>", "<enter>") // back, same model, same answer
	if w.Settings().USBSSH {
		t.Error("USB SSH came back on")
	}
}

func TestUSBIsNotOfferedWithoutASuitablePort(t *testing.T) {
	d, w := start(t, nil)
	d.keys("<enter>", "<enter>", "<enter>")
	pick(t, d, "3b")
	d.sees("Connect the Pi to Wi-Fi?")
	if w.Settings().USBSSH {
		t.Error("USB SSH on for a Pi 3B")
	}
}

func TestImageThatCannotBootIsStopped(t *testing.T) {
	d, _ := start(t, func(e *Env, _ *config.Settings) { e.Images = []string{"/img/raspios-trixie-arm64-lite.img.xz"} })
	d.keys("<enter>", "<enter>", "<enter>")
	pick(t, d, "zerow")
	d.sees("armhf")
}

func TestPasswordsMustMatch(t *testing.T) {
	d, _ := start(t, nil)
	d.keys("<enter>", "<enter>", "<enter>")
	d.keys(piKeys...)
	d.keys("n", "<enter>", "<enter>", "<enter>", "right", "<enter>", "wrong", "<enter>")
	d.sees("do not match")
}

func TestBrokenKeyPairIsReportedAtTheHostname(t *testing.T) {
	d, _ := start(t, func(e *Env, _ *config.Settings) {
		e.KeyExists = func(string) (bool, error) { return false, errors.New("exists without its .pub file") }
	})
	d.keys("<enter>", "<enter>", "<enter>")
	d.keys(piKeys...)
	d.keys("n", "<enter>")
	d.sees("without its .pub")
}

func TestExistingKeySkipsThePassphrase(t *testing.T) {
	d, w := start(t, func(e *Env, _ *config.Settings) {
		e.KeyExists = func(string) (bool, error) { return true, nil }
	})
	d.keys("<enter>", "<enter>", "<enter>")
	d.keys(piKeys...)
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
