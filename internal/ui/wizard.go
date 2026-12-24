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

	"github.com/anoopknayak/rpi-provision/internal/bootcfg"
	"github.com/anoopknayak/rpi-provision/internal/config"
	"github.com/anoopknayak/rpi-provision/internal/device"
	"github.com/anoopknayak/rpi-provision/internal/layout"
	"github.com/anoopknayak/rpi-provision/internal/pi"
)

// Env is what the wizard can offer and look up.
type Env struct {
	Disks      []device.Disk
	Images     []string
	Inspect    func(image string) (layout.Table, error)
	KeyExists  func(path string) (bool, error)
	Home       string
	FormatOnly bool
}

type screen struct {
	name  string
	skip  func() bool
	form  func() *huh.Form // nil: the partition screen
	intro func() string
}

type Wizard struct {
	env     Env
	s       config.Settings
	screens []screen
	at      int
	form    *huh.Form
	size    tea.WindowSizeMsg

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
	if len(env.Images) > 0 {
		w.s.Image = env.Images[0]
	}
	if len(env.Images) == 1 {
		w.table, _ = env.Inspect(w.s.Image) // the caller has checked it
	}
	formatOnly := func() bool { return env.FormatOnly }
	w.screens = []screen{
		{name: "Image", form: w.imageForm, skip: func() bool { return len(env.Images) < 2 }},
		{name: "Card", form: w.deviceForm},
		{name: "Erase", form: w.eraseForm, intro: w.contents, skip: func() bool { return w.Disk().Blank() }},
		{name: "Partitions", skip: formatOnly},
		{name: "Pi", form: w.modelForm, skip: formatOnly},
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
		return w, w.next()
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
	if s := w.screens[w.at]; w.form == nil {
		parts = append(parts, w.parts.view(w.width()))
	} else {
		if s.intro != nil {
			parts = append(parts, s.intro(), "")
		}
		parts = append(parts, w.form.View(), "", dimStyle.Render("esc previous screen · ctrl+c quit without changes"))
	}
	v := tea.NewView(lipgloss.NewStyle().Padding(1, 2).Render(strings.Join(parts, "\n")))
	v.AltScreen = true
	return v
}

func (w *Wizard) imageForm() *huh.Form {
	var options []huh.Option[string]
	for _, path := range w.env.Images {
		options = append(options, huh.NewOption(filepath.Base(path), path))
	}
	return huh.NewForm(huh.NewGroup(huh.NewSelect[string]().
		Title("Which image?").Options(options...).Value(&w.s.Image).
		Validate(func(path string) (err error) {
			w.table, err = w.env.Inspect(path)
			return err
		})))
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

func (w *Wizard) modelForm() *huh.Form {
	var options []huh.Option[string]
	for _, m := range pi.Models {
		options = append(options, huh.NewOption(m.Name, m.ID))
	}
	return huh.NewForm(
		huh.NewGroup(huh.NewSelect[string]().Title("Which Raspberry Pi is this card for?").
			Options(options...).Value(&w.s.Model).Validate(func(id string) error {
			m, _ := pi.Find(id)
			if err := m.CheckImage(w.s.Image); err != nil {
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
