// Package config holds the user's choices, whether typed or read from a file.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/pi"
)

// Erase is what to do with a card that already holds data.
type Erase string

const (
	EraseUnset Erase = ""
	EraseQuick Erase = "quick"
	EraseFull  Erase = "full"
)

type Settings struct {
	Image, SHA256 string
	OS            string // edition ID, see package catalog; empty: use Image
	OSVersion     string // catalog.Latest or a release date
	Device        string
	Erase         Erase
	Model         string // see package pi; empty: not checked
	USBSSH        bool   // SSH over the USB cable
	Hostname      string
	Timezone      string
	Layout        *layout.Choice // nil: the default for the card's size
	Wifi          *bootcfg.Wifi  // nil: Ethernet only
	WifiOpen      bool           // the network has no password

	User             string
	UserPassword     string
	PasswordlessSudo bool

	KeyPath       string // empty: ~/.ssh/rpi_<hostname>
	KeyPassphrase string
	AddHost       bool
}

type file struct {
	Image    string
	SHA256   string
	OS       *struct{ Edition, Arch, Version string }
	Device   string
	Erase    Erase
	Model    string
	USB      struct{ SSH bool }
	Hostname string
	Timezone string
	Layout   *struct {
		SeparateHome bool `toml:"separate_home"`
		Root, Home   string
	}
	Wifi *struct {
		SSID, Country string
		Hidden, Open  bool
	}
	User struct {
		Name             string
		PasswordlessSudo bool `toml:"passwordless_sudo"`
	}
	SSH struct {
		Key     string
		AddHost *bool `toml:"add_host"`
	}
}

// Load reads a TOML file on top of the given defaults.
func Load(path string, s Settings) (Settings, error) {
	var f file
	meta, err := toml.DecodeFile(path, &f)
	if err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		switch key := unknown[0].String(); key {
		case "wifi.password":
			return s, fmt.Errorf("%s: wifi.password does not belong in a file; set RPI_WIFI_PASSWORD or wait to be asked", path)
		case "user.password":
			return s, fmt.Errorf("%s: user.password does not belong in a file; set RPI_USER_PASSWORD or wait to be asked", path)
		default:
			return s, fmt.Errorf("%s: unknown setting %q", path, key)
		}
	}

	override(&s.Image, f.Image)
	override(&s.SHA256, f.SHA256)
	override(&s.Device, f.Device)
	override(&s.Model, f.Model)
	if f.OS != nil {
		switch {
		case f.Image != "":
			return s, fmt.Errorf("%s: image and [os] are both set: choose one", path)
		case f.SHA256 != "":
			return s, fmt.Errorf("%s: remove sha256: downloads for [os] are always checked against the published checksum", path)
		case f.OS.Edition == "":
			return s, fmt.Errorf("%s: os.edition is missing: use lite, desktop or full", path)
		}
		s.OS = f.OS.Edition + "-" + cmp.Or(f.OS.Arch, defaultArch(s.Model))
		s.OSVersion = cmp.Or(f.OS.Version, catalog.Latest)
		if err := s.CheckOS(); err != nil {
			return s, fmt.Errorf("%s: %w", path, err)
		}
	}
	s.USBSSH = f.USB.SSH
	override(&s.Hostname, f.Hostname)
	override(&s.Timezone, f.Timezone)
	override(&s.User, f.User.Name)
	override(&s.KeyPath, f.SSH.Key)
	s.PasswordlessSudo = f.User.PasswordlessSudo
	if f.SSH.AddHost != nil {
		s.AddHost = *f.SSH.AddHost
	}
	if !slices.Contains([]Erase{EraseUnset, EraseQuick, EraseFull}, f.Erase) {
		return s, fmt.Errorf(`%s: erase must be "quick" or "full", not %q`, path, f.Erase)
	}
	s.Erase = f.Erase
	if f.Wifi != nil {
		s.Wifi = &bootcfg.Wifi{SSID: f.Wifi.SSID, Country: strings.ToUpper(f.Wifi.Country), Hidden: f.Wifi.Hidden}
		s.WifiOpen = f.Wifi.Open
	}
	if f.Layout != nil {
		c := layout.Choice{SeparateHome: f.Layout.SeparateHome}
		if !c.SeparateHome && (f.Layout.Root != "" || f.Layout.Home != "") {
			return s, fmt.Errorf("%s: layout sizes need separate_home = true", path)
		}
		if c.SeparateHome {
			if c.Root, err = layout.ParseSize(f.Layout.Root); err != nil {
				return s, fmt.Errorf("%s: layout.root: %w", path, err)
			}
			if f.Layout.Home != "" && f.Layout.Home != "rest" {
				if c.Home, err = layout.ParseSize(f.Layout.Home); err != nil {
					return s, fmt.Errorf("%s: layout.home: %w", path, err)
				}
			}
		}
		s.Layout = &c
	}
	return s, nil
}

// defaultArch is 64-bit unless the model cannot run it. Validate reports an
// unknown model.
func defaultArch(model string) string {
	if m, _ := pi.Find(model); m.CheckImage("-arm64") != nil {
		return "armhf"
	}
	return "arm64"
}

func override(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

// ReadSecrets fills in passwords from the environment.
func (s *Settings) ReadSecrets(getenv func(string) string) {
	override(&s.UserPassword, getenv("RPI_USER_PASSWORD"))
	override(&s.KeyPassphrase, getenv("RPI_KEY_PASSPHRASE"))
	if s.Wifi != nil {
		override(&s.Wifi.Password, getenv("RPI_WIFI_PASSWORD"))
	}
}

// KeyFile is the private key's path.
func (s Settings) KeyFile(home string) string {
	switch {
	case s.KeyPath == "":
		return filepath.Join(home, ".ssh", "rpi_"+s.Hostname)
	case strings.HasPrefix(s.KeyPath, "~/"):
		return filepath.Join(home, s.KeyPath[2:])
	}
	return s.KeyPath
}

func (s Settings) Validate() error {
	var errs []error
	if s.Image == "" && s.OS == "" {
		errs = append(errs, errors.New("no image given"))
	}
	errs = append(errs, s.checkModel(), CheckHostname(s.Hostname), CheckTimezone(s.Timezone), CheckUser(s.User),
		CheckUserPassword(s.UserPassword), CheckKeyPassphrase(s.KeyPassphrase))
	if s.Wifi != nil {
		errs = append(errs, CheckSSID(s.Wifi.SSID), CheckCountry(s.Wifi.Country))
		switch {
		case s.WifiOpen:
		case s.Wifi.Password == "":
			errs = append(errs, errors.New("the Wi-Fi network needs a password: set RPI_WIFI_PASSWORD, or wifi.open for an open network"))
		default:
			errs = append(errs, CheckWifiPassword(s.Wifi.Password))
		}
	}
	return errors.Join(errs...)
}

// CheckOS checks the edition and version, but not whether that release exists.
func (s Settings) CheckOS() error {
	if s.OS == "" {
		return nil
	}
	if _, ok := catalog.Find(s.OS); !ok {
		return fmt.Errorf("unknown edition %q: use one of %s", s.OS, catalog.IDs())
	}
	return catalog.CheckVersion(s.OSVersion)
}

func (s Settings) checkModel() error {
	m, ok := pi.Find(s.Model)
	switch {
	case !ok:
		return fmt.Errorf("unknown model %q: use one of %s", s.Model, pi.IDs())
	case s.USBSSH && s.Model == "":
		return fmt.Errorf("usb.ssh needs a model: use one of %s", pi.IDs())
	case s.USBSSH && m.USBPort == "":
		return fmt.Errorf("the %s has no port for SSH over USB", m.Name)
	}
	return m.CheckImage(cmp.Or(s.OS, s.Image))
}

var (
	hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	userPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`) // the image's own rule
	countryPattern  = regexp.MustCompile(`^[A-Z]{2}$`)
	hexKeyPattern   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

	systemUsers = []string{"root", "daemon", "bin", "sys", "sync", "games", "man", "lp", "mail", "news", "uucp",
		"proxy", "www-data", "backup", "list", "irc", "nobody", "sshd", "messagebus", "avahi", "polkitd"}
)

func CheckHostname(v string) error {
	if !hostnamePattern.MatchString(v) {
		return errors.New("hostname: use lower-case letters, digits and hyphens, up to 63 characters")
	}
	return nil
}

func CheckTimezone(v string) error {
	if _, err := time.LoadLocation(v); err != nil || v == "Local" {
		return fmt.Errorf("unknown timezone %q: use a name such as Europe/London", v)
	}
	return nil
}

func CheckUser(v string) error {
	if !userPattern.MatchString(v) {
		return errors.New("user name: start with a lower-case letter, then letters, digits and hyphens, up to 32 characters")
	}
	if slices.Contains(systemUsers, v) {
		return fmt.Errorf("user name %q is reserved by the system", v)
	}
	return nil
}

func CheckUserPassword(v string) error {
	if v == "" || strings.ContainsAny(v, "\r\n\x00") {
		return errors.New("the user needs a password for the console and sudo")
	}
	return nil
}

func CheckKeyPassphrase(v string) error {
	if v != "" && len(v) < 5 {
		return errors.New("key passphrase: use at least 5 characters, or none")
	}
	return nil
}

func CheckSSID(v string) error {
	if len(v) == 0 || len(v) > 32 || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
		return errors.New("Wi-Fi name: 1 to 32 bytes")
	}
	return nil
}

func CheckWifiPassword(v string) error {
	ascii := !strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r > '~' })
	if hexKeyPattern.MatchString(v) || ascii && len(v) >= 8 && len(v) <= 63 {
		return nil
	}
	return errors.New("Wi-Fi password: 8 to 63 plain characters")
}

func CheckCountry(v string) error {
	if !countryPattern.MatchString(v) {
		return errors.New("Wi-Fi country: use a two-letter code such as US")
	}
	return nil
}
