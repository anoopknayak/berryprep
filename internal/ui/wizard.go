// Package ui asks the questions and shows progress. It never touches a disk.
package ui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/pi"
)

// Env is what the wizard can offer and look up.
type Env struct {
	Disks       []device.Disk
	Listings    []catalog.Listing // official images; empty if they could not be looked up
	ListingNote string            // why some or all are missing, or ""
	Images      []string          // local files
	Inspect     func(image string) (layout.Table, error)
	Resolve     func(edition, version string) (image string, table layout.Table, err error)
	Cached      func(edition, version string) bool // already downloaded
	Download    func(image string) string          // for the summary, or "" if nothing is downloaded
	KeyExists   func(path string) (bool, error)
	Home        string
	FormatOnly  bool
}

// source is where the image comes from: one of the two is set.
type source struct{ edition, file string }

const (
	newestShown = 5  // versions listed before asking for older ones
	olderChoice = "" // stands for "Show older versions…" in the version list
)

type screen struct {
	name  string
	skip  func() bool
	form  func() *huh.Form // nil: the partition screen
	intro func() string
	// after acts on the answer. It returns true to stay on this screen for now.
	after func() (tea.Cmd, bool)
}

// lookedUp is the result of Env.Resolve.
type lookedUp struct {
	image string
	table layout.Table
	err   error
}

type Wizard struct {
	env     Env
	s       config.Settings
	screens []screen
	at      int
	form    *huh.Form
	size    tea.WindowSizeMsg

	fixed       bool // there is only one image and nothing to explain, so it is not asked for
	source      source
	version     string
	versionsFor string // edition that the version answers belong to
	older       bool   // all versions are listed
	resolved    string // edition and version that the image and table belong to
	looking     bool   // a lookup is running
	failed      error  // why the last lookup failed, until a screen is opened

	disk     string
	table    layout.Table
	parts    partitions
	partsFor string // disk and image the partition screen was set up for

	wifi             bootcfg.Wifi
	useWifi          bool
	usbFor           string // model that the USB suggestion was made for
	repeatPassword   string
	repeatPassphrase string
	typed            string
	confirmed        bool
}

func NewWizard(env Env, s config.Settings) *Wizard {
	w := &Wizard{env: env, s: s, useWifi: true, disk: env.Disks[0].Name}
	if s.Wifi != nil {
		w.wifi = *s.Wifi
	}
	if w.s.Erase == config.EraseUnset {
		w.s.Erase = config.EraseQuick
	}
	if s.Model == "" {
		w.s.Model = pi.Models[0].ID
	}
	w.usbFor = "(none)"
	if w.fixed = len(env.Listings) == 0 && env.ListingNote == "" && len(env.Images) == 1; w.fixed {
		w.s.Image = env.Images[0]
		w.table, _ = env.Inspect(w.s.Image) // the caller has checked it
	}
	formatOnly := func() bool { return env.FormatOnly }
	w.screens = []screen{
		{name: "Pi", form: w.modelForm, skip: formatOnly},
		{name: "Image", form: w.imageForm, skip: func() bool { return env.FormatOnly || w.fixed }},
		{name: "Version", form: w.versionForm, after: w.useVersion, skip: func() bool {
			return env.FormatOnly || len(env.Listings) == 0 || w.source.file != ""
		}},
		{name: "Card", form: w.deviceForm},
		{name: "Erase", form: w.eraseForm, intro: w.contents, skip: func() bool { return w.Disk().Blank() }},
		{name: "Partitions", skip: formatOnly},
		{name: "Wi-Fi", form: w.wifiForm, skip: formatOnly},
		{name: "User and SSH", form: w.hostForm, skip: formatOnly},
		{name: "Summary", form: w.confirmForm, intro: w.summary},
	}
	for w.skipped() {
		w.at++
	}
	return w
}

// Confirmed is true once the device name was typed on the last screen.
func (w *Wizard) Confirmed() bool { return w.confirmed }

func (w *Wizard) Disk() device.Disk {
	for _, d := range w.env.Disks {
		if d.Name == w.disk {
			return d
		}
	}
	return device.Disk{}
}

func (w *Wizard) Settings() config.Settings {
	s := w.s
	s.Device = w.Disk().Path
	choice := w.parts.choice
	s.Layout, s.Wifi = &choice, nil
	s.USBSSH = s.USBSSH && w.model().USBPort != ""
	if w.useWifi && !w.env.FormatOnly {
		wifi := w.wifi
		wifi.Country = strings.ToUpper(wifi.Country)
		s.Wifi, s.WifiOpen = &wifi, wifi.Password == ""
	}
	return s
}

func (w *Wizard) skipped() bool {
	s := w.screens[w.at]
	return s.skip != nil && s.skip()
}

func (w *Wizard) Init() tea.Cmd { return w.open() }

// open shows the current screen. Forms cannot be reused after completion, so
// each visit builds a new one on top of the stored answers.
func (w *Wizard) open() tea.Cmd {
	w.failed = nil
	if w.screens[w.at].form == nil {
		w.form = nil
		if key := w.disk + "\n" + w.s.Image; w.partsFor != key {
			d := w.Disk()
			w.parts = newPartitions(d.Title(), w.table, d.Size, layout.Default(w.table, d.Size))
			w.partsFor = key
		}
		return nil
	}
	keys := huh.NewDefaultKeyMap()
	keys.Select.Filter.SetEnabled(false)
	w.form = w.screens[w.at].form().WithKeyMap(keys).WithWidth(w.width())
	return tea.Batch(w.form.Init(), w.updateForm(w.size))
}

func (w *Wizard) width() int { return min(max(w.size.Width-4, 40), 76) }

func (w *Wizard) updateForm(msg tea.Msg) tea.Cmd {
	m, cmd := w.form.Update(msg)
	w.form = m.(*huh.Form)
	return cmd
}

// answered goes on to the next screen unless the answer needs more work.
func (w *Wizard) answered() tea.Cmd {
	if after := w.screens[w.at].after; after != nil {
		if cmd, stay := after(); stay {
			return cmd
		}
	}
	return w.next()
}

func (w *Wizard) next() tea.Cmd {
	for w.at++; w.at < len(w.screens); w.at++ {
		if !w.skipped() {
			return w.open()
		}
	}
	w.at--
	w.confirmed = true
	return tea.Quit
}

func (w *Wizard) back() tea.Cmd {
	for i := w.at - 1; i >= 0; i-- {
		if s := w.screens[i]; s.skip == nil || !s.skip() {
			w.at = i
			return w.open()
		}
	}
	return nil
}

func (w *Wizard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if w.confirmed {
		return w, nil
	}
	if w.looking {
		return w, w.whileLooking(msg)
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		w.size = msg
		if w.form != nil {
			w.form = w.form.WithWidth(w.width())
		}
	case tea.KeyPressMsg:
		switch key := msg.String(); {
		case key == "ctrl+c":
			return w, tea.Quit
		case key == "esc":
			return w, w.back()
		case w.form == nil && key == "enter":
			if w.parts.err() != nil {
				return w, nil
			}
			return w, w.next()
		case w.form == nil:
			w.parts.key(key)
			return w, nil
		}
	}
	if w.form == nil {
		return w, nil
	}
	cmd := w.updateForm(msg)
	if w.form.State == huh.StateCompleted {
		return w, w.answered()
	}
	return w, cmd
}

func (w *Wizard) View() tea.View {
	var trail []string
	for i, s := range w.screens {
		if s.skip != nil && s.skip() {
			continue
		}
		style := dimStyle
		if i == w.at {
			style = headStyle
		}
		trail = append(trail, style.Render(s.name))
	}
	parts := []string{strings.Join(trail, dimStyle.Render(" › ")), ""}
	if s := w.screens[w.at]; w.looking {
		parts = append(parts, "Looking up "+w.version+"…", "", dimStyle.Render("ctrl+c quit without changes"))
	} else if w.form == nil {
		parts = append(parts, w.parts.view(w.width()))
	} else {
		if w.failed != nil {
			parts = append(parts, errStyle.Width(w.width()).Render(w.failed.Error()), "")
		}
		if s.intro != nil {
			parts = append(parts, s.intro(), "")
		}
		parts = append(parts, w.form.View(), "", dimStyle.Render("esc previous screen · ctrl+c quit without changes"))
	}
	v := tea.NewView(lipgloss.NewStyle().Padding(1, 2).Render(strings.Join(parts, "\n")))
	v.AltScreen = true
	return v
}

// offered lists the editions with a release that runs on the model, then all
// local files.
func (w *Wizard) offered(m pi.Model) []huh.Option[source] {
	var options []huh.Option[source]
	for _, l := range w.env.Listings {
		if len(l.Versions) > 0 && m.CheckImage(l.ID) == nil {
			options = append(options, huh.NewOption(l.Name, source{edition: l.ID}))
		}
	}
	for _, path := range w.env.Images {
		options = append(options, huh.NewOption("File: "+filepath.Base(path), source{file: path}))
	}
	return options
}

// choose is a list that scrolls if it is long. It starts at the stored answer,
// or at the first option if that answer is not in the list.
func choose[T comparable](title, description string, options []huh.Option[T], answer *T) *huh.Select[T] {
	list := huh.NewSelect[T]().Title(title).Description(description).Options(options...).Value(answer)
	if len(options) > 10 {
		list.Height(13) // with the title and description
	}
	return list
}

func (w *Wizard) imageForm() *huh.Form {
	return huh.NewForm(huh.NewGroup(
		choose("Which operating system?", w.env.ListingNote, w.offered(w.model()), &w.source).Validate(w.useSource)))
}

func (w *Wizard) useSource(from source) error {
	if from.file == "" {
		if w.versionsFor != from.edition {
			w.versionsFor, w.version, w.older = from.edition, w.versions()[0], false
		}
		return nil
	}
	if err := w.model().CheckImage(from.file); err != nil {
		return err
	}
	table, err := w.env.Inspect(from.file)
	if err != nil {
		return err
	}
	w.s.Image, w.table, w.resolved = from.file, table, ""
	return nil
}

// versions lists those of the chosen edition.
func (w *Wizard) versions() []string {
	for _, l := range w.env.Listings {
		if l.ID == w.source.edition {
			return l.Versions
		}
	}
	return nil
}

func (w *Wizard) versionForm() *huh.Form {
	versions := w.versions()
	more := !w.older && len(versions) > newestShown
	if more {
		versions = versions[:newestShown]
	}
	var options []huh.Option[string]
	for i, v := range versions {
		text := v
		if i == 0 {
			text += " · latest"
		}
		if w.env.Cached(w.source.edition, v) {
			text += " · downloaded"
		}
		options = append(options, huh.NewOption(text, v))
	}
	if more {
		options = append(options, huh.NewOption("Show older versions…", olderChoice))
	}
	return huh.NewForm(huh.NewGroup(
		choose("Which version?", "Looking up the details can take a few seconds.", options, &w.version)))
}

func (w *Wizard) release() string { return w.source.edition + "\n" + w.version }

// useVersion looks up the chosen version in the background, so that ctrl+c
// keeps working.
func (w *Wizard) useVersion() (tea.Cmd, bool) {
	if w.version == olderChoice {
		w.older, w.version = true, w.versions()[newestShown]
		return w.open(), true
	}
	if w.resolved == w.release() {
		return nil, false
	}
	w.looking = true
	edition, version := w.source.edition, w.version
	return func() tea.Msg {
		image, table, err := w.env.Resolve(edition, version)
		return lookedUp{image, table, err}
	}, true
}

// whileLooking drops all keys but ctrl+c: they would answer screens that are
// not visible yet, and the functions in Env must not run at the same time.
func (w *Wizard) whileLooking(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		w.size = msg
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return tea.Quit
		}
	case lookedUp:
		w.looking = false
		if msg.err != nil {
			cmd := w.open()
			w.failed = msg.err
			return cmd
		}
		w.s.Image, w.table, w.resolved = msg.image, msg.table, w.release()
		return w.next()
	}
	return nil
}

func (w *Wizard) deviceForm() *huh.Form {
	var options []huh.Option[string]
	for _, d := range w.env.Disks {
		options = append(options, huh.NewOption(fmt.Sprintf("%s · %s · %s", d.Path, d.Title(), layout.FormatSize(d.Size)), d.Name))
	}
	return huh.NewForm(huh.NewGroup(huh.NewSelect[string]().
		Title("Which card?").Description("Only removable USB devices that are not in use are listed.").
		Options(options...).Value(&w.disk)))
}

func (w *Wizard) contents() string {
	d := w.Disk()
	lines := []string{d.Path + " already holds data:"}
	for _, p := range d.Partitions {
		lines = append(lines, "  "+strings.Join(strings.Fields(fmt.Sprintf("%s  %s %s %s", p.Path, layout.FormatSize(p.Size), p.FSType, p.Label)), " "))
	}
	if len(d.Partitions) == 0 {
		lines = append(lines, "  "+strings.TrimSpace(d.TableType+" "+d.FSType))
	}
	return strings.Join(lines, "\n")
}

func (w *Wizard) eraseForm() *huh.Form {
	return huh.NewForm(huh.NewGroup(huh.NewSelect[config.Erase]().
		Title("How should it be erased?").
		Options(
			huh.NewOption("Quick: remove the old partitions", config.EraseQuick),
			huh.NewOption("Full: overwrite everything with zeros (slow)", config.EraseFull),
		).Value(&w.s.Erase)))
}

func (w *Wizard) model() pi.Model {
	m, _ := pi.Find(w.s.Model) // only known models are offered
	return m
}

// checkModel fails if there is no image to offer for the model.
func (w *Wizard) checkModel(m pi.Model) error {
	if w.fixed {
		return m.CheckImage(w.s.Image)
	}
	if len(w.offered(m)) == 0 {
		return fmt.Errorf("found no image that the %s can run: get a 32-bit (armhf) one and use --image", m.Name)
	}
	return nil
}

func (w *Wizard) modelForm() *huh.Form {
	var options []huh.Option[string]
	for _, m := range pi.Models {
		options = append(options, huh.NewOption(m.Name, m.ID))
	}
	return huh.NewForm(
		huh.NewGroup(huh.NewSelect[string]().Title("Which Raspberry Pi is this card for?").
			Options(options...).Value(&w.s.Model).Validate(func(id string) error {
			m, _ := pi.Find(id)
			if err := w.checkModel(m); err != nil {
				return err
			}
			if w.usbFor != id {
				w.usbFor, w.s.USBSSH = id, m.USBDefault
			}
			return nil
		})),
		huh.NewGroup(huh.NewConfirm().Title("Allow SSH over a USB cable?").
			DescriptionFunc(func() string {
				return "Works from the first boot, without Wi-Fi. Uses " + w.model().USBPort + ".\n" +
					"That port can then no longer be used for keyboards or drives."
			}, &w.s.Model).
			Value(&w.s.USBSSH)).WithHideFunc(func() bool { return w.model().USBPort == "" }),
	)
}

func (w *Wizard) wifiForm() *huh.Form {
	return huh.NewForm(
		huh.NewGroup(huh.NewConfirm().Title("Connect the Pi to Wi-Fi?").Description(w.model().WifiNote()).Value(&w.useWifi)),
		huh.NewGroup(
			huh.NewInput().Title("Network name").Value(&w.wifi.SSID).Validate(config.CheckSSID),
			huh.NewInput().Title("Password").Description("Leave empty for an open network.").
				EchoMode(huh.EchoModePassword).Value(&w.wifi.Password).Validate(func(v string) error {
				if v == "" {
					return nil
				}
				return config.CheckWifiPassword(v)
			}),
			huh.NewInput().Title("Country code").Description("Where the Pi is used, such as US or IN. Wi-Fi stays off without it.").
				Value(&w.wifi.Country).Validate(func(v string) error { return config.CheckCountry(strings.ToUpper(v)) }),
			huh.NewConfirm().Title("Is the network hidden?").Value(&w.wifi.Hidden),
		).WithHideFunc(func() bool { return !w.useWifi }),
	)
}

func (w *Wizard) keyExists() (bool, error) { return w.env.KeyExists(w.s.KeyFile(w.env.Home)) }

func (w *Wizard) hostForm() *huh.Form {
	same := func(first *string) func(string) error {
		return func(v string) error {
			if v != *first {
				return errors.New("they do not match")
			}
			return nil
		}
	}
	return huh.NewForm(
		huh.NewGroup(
			huh.NewInput().Title("Hostname").Value(&w.s.Hostname).Validate(func(v string) error {
				if err := config.CheckHostname(v); err != nil {
					return err
				}
				s := w.s
				s.Hostname = v
				_, err := w.env.KeyExists(s.KeyFile(w.env.Home))
				return err
			}),
			huh.NewInput().Title("Timezone").Value(&w.s.Timezone).Validate(config.CheckTimezone),
			huh.NewInput().Title("User name").Value(&w.s.User).Validate(config.CheckUser),
			huh.NewInput().Title("Password").Description("For the console and sudo. SSH only accepts the key.").
				EchoMode(huh.EchoModePassword).Value(&w.s.UserPassword).Validate(config.CheckUserPassword),
			huh.NewInput().Title("Repeat password").
				EchoMode(huh.EchoModePassword).Value(&w.repeatPassword).Validate(same(&w.s.UserPassword)),
		),
		huh.NewGroup(
			huh.NewInput().Title("Passphrase for the new SSH key").Description("Optional.").
				EchoMode(huh.EchoModePassword).Value(&w.s.KeyPassphrase).Validate(config.CheckKeyPassphrase),
			huh.NewInput().Title("Repeat passphrase").
				EchoMode(huh.EchoModePassword).Value(&w.repeatPassphrase).Validate(same(&w.s.KeyPassphrase)),
		).WithHideFunc(func() bool { found, _ := w.keyExists(); return found }),
		huh.NewGroup(huh.NewConfirm().Title("Add the Pi to ~/.ssh/config?").Value(&w.s.AddHost)),
	)
}

func (w *Wizard) confirmForm() *huh.Form {
	w.typed = ""
	name := w.disk
	return huh.NewForm(huh.NewGroup(huh.NewInput().
		Title("Type " + name + " to erase this card and start").Value(&w.typed).
		Validate(func(v string) error {
			if v != name {
				return fmt.Errorf("type %s to continue, or press esc to go back", name)
			}
			return nil
		})))
}

func (w *Wizard) summary() string { return Summary(w.env, w.Disk(), w.table, w.Settings()) }

// Summary lists everything that is about to happen, without any passwords.
func Summary(env Env, d device.Disk, table layout.Table, s config.Settings) string {
	erase := string(s.Erase)
	if d.Blank() {
		erase = "not needed, the card is blank"
	}
	warning := ""
	rows := [][2]string{{"Card", fmt.Sprintf("%s · %s · %s", d.Path, d.Title(), layout.FormatSize(d.Size))}, {"Erase", erase}}
	if env.FormatOnly {
		rows = append(rows, [2]string{"Result", "one empty FAT32 partition, no operating system"})
	} else {
		key := s.KeyFile(env.Home)
		if found, _ := env.KeyExists(key); found {
			key += " (existing key)"
		} else {
			key += " (new)"
		}
		model, _ := pi.Find(s.Model)
		usb := "off"
		if s.USBSSH {
			usb = "on, at " + bootcfg.USBAddress
		}
		if s.Wifi != nil {
			warning = model.WifiWarning(s.Wifi.SSID)
		}
		rows = append(rows,
			[2]string{"Pi", model.Name},
			[2]string{"USB SSH", usb},
			[2]string{"Image", filepath.Base(s.Image)},
		)
		if env.Download != nil {
			if text := env.Download(s.Image); text != "" {
				rows = append(rows, [2]string{"Download", text})
			}
		}
		rows = append(rows,
			[2]string{"Partitions", describe(table, d.Size, *s.Layout)},
			[2]string{"Network", network(s)},
			[2]string{"Host", fmt.Sprintf("%s · user %s · %s", s.Hostname, s.User, s.Timezone)},
			[2]string{"SSH key", key},
		)
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%-11s %s\n", r[0], r[1])
	}
	if warning != "" {
		fmt.Fprintf(&b, "\nWarning: %s\n", warning)
	}
	return strings.TrimRight(b.String(), "\n")
}

func network(s config.Settings) string {
	switch {
	case s.Wifi == nil:
		return "Ethernet only"
	case s.WifiOpen:
		return fmt.Sprintf("%s (%s, open network)", s.Wifi.SSID, s.Wifi.Country)
	}
	return fmt.Sprintf("%s (%s)", s.Wifi.SSID, s.Wifi.Country)
}

func describe(t layout.Table, disk int64, c layout.Choice) string {
	p, err := layout.New(t, disk, c)
	if err != nil {
		return err.Error()
	}
	text := "root " + layout.FormatSize(p.Root.Bytes())
	if p.HasHome() {
		text += " · home " + layout.FormatSize(p.Home.Bytes())
	}
	return text
}
