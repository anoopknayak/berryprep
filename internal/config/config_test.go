package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anoopknayak/rpi-provision/internal/bootcfg"
	"github.com/anoopknayak/rpi-provision/internal/layout"
)

func load(t *testing.T, text string) (Settings, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path, Settings{User: "me", Timezone: "UTC", AddHost: true})
}

func TestLoad(t *testing.T) {
	s, err := load(t, `
image = "raspios.img.xz"
device = "usb-Lexar_RW310-0:0"
erase = "quick"
hostname = "mypi"
timezone = "Asia/Kolkata"

[layout]
separate_home = true
root = "12GiB"
home = "rest"

[wifi]
ssid = "Home Net"
country = "in"
hidden = true

[user]
name = "anoop"
passwordless_sudo = true

[ssh]
key = "/keys/mypi"
add_host = false
`)
	if err != nil {
		t.Fatal(err)
	}
	if *s.Layout != (layout.Choice{SeparateHome: true, Root: 12 << 30}) {
		t.Errorf("layout = %+v", *s.Layout)
	}
	if *s.Wifi != (bootcfg.Wifi{SSID: "Home Net", Country: "IN", Hidden: true}) {
		t.Errorf("wifi = %+v", *s.Wifi)
	}
	s.Layout, s.Wifi = nil, nil
	want := Settings{
		Image: "raspios.img.xz", Device: "usb-Lexar_RW310-0:0", Erase: EraseQuick,
		Hostname: "mypi", Timezone: "Asia/Kolkata", User: "anoop", PasswordlessSudo: true, KeyPath: "/keys/mypi",
	}
	if s != want {
		t.Errorf("got  %+v\nwant %+v", s, want)
	}
}

func TestUSBSettings(t *testing.T) {
	s, err := load(t, "model = 'zero2w'\n[usb]\nssh = true")
	if err != nil || s.Model != "zero2w" || !s.USBSSH {
		t.Fatalf("model = %q, usb = %v, err = %v", s.Model, s.USBSSH, err)
	}
	if s, _ := load(t, "model = 'zero2w'"); s.USBSSH {
		t.Error("USB SSH on without being asked for")
	}
}

func TestLoadKeepsDefaults(t *testing.T) {
	s, err := load(t, `hostname = "mypi"`)
	if err != nil {
		t.Fatal(err)
	}
	if s.User != "me" || s.Timezone != "UTC" || !s.AddHost || s.Layout != nil || s.Wifi != nil {
		t.Errorf("got %+v", s)
	}
}

func TestLoadRejects(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"password in the file":  {"[wifi]\nssid = 'x'\npassword = 'hunter22'", "RPI_WIFI_PASSWORD"},
		"user password in file": {"[user]\npassword = 'x'", "RPI_USER_PASSWORD"},
		"misspelt key":          {"hostnme = 'x'", "hostnme"},
		"unknown erase":         {"erase = 'maybe'", "erase"},
		"bad size":              {"[layout]\nseparate_home = true\nroot = '12GB'", "12GB"},
		"size without home":     {"[layout]\nseparate_home = false\nroot = '12GiB'", "separate_home"},
		"broken TOML":           {"hostname = ", "config.toml"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "hunter22") {
				t.Error("the error repeats the password")
			}
		})
	}
}

func TestExampleFileLoads(t *testing.T) {
	s, err := Load("../../config.example.toml", Settings{})
	if err != nil {
		t.Fatal(err)
	}
	s.Wifi.Password = "password1"
	s.UserPassword = "x"
	if err := s.Validate(); err != nil {
		t.Error(err)
	}
}

func valid() Settings {
	return Settings{
		Image: "x.img.xz", Hostname: "mypi", Timezone: "UTC", User: "anoop", UserPassword: "pw",
		Wifi: &bootcfg.Wifi{SSID: "net", Password: "password1", Country: "US"},
	}
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*Settings)
		want   string
	}{
		"no image":           {func(s *Settings) { s.Image = "" }, "image"},
		"no password":        {func(s *Settings) { s.UserPassword = "" }, "password"},
		"no Wi-Fi password":  {func(s *Settings) { s.Wifi.Password = "" }, "RPI_WIFI_PASSWORD"},
		"bad hostname":       {func(s *Settings) { s.Hostname = "my_pi" }, "hostname"},
		"unknown timezone":   {func(s *Settings) { s.Timezone = "Mars/Base" }, "timezone"},
		"unknown model":      {func(s *Settings) { s.Model = "zero9" }, "zero2w"},
		"USB without model":  {func(s *Settings) { s.USBSSH = true }, "model"},
		"USB on a Pi 3":      {func(s *Settings) { s.Model, s.USBSSH = "3b", true }, "USB"},
		"64-bit on a Zero W": {func(s *Settings) { s.Model, s.Image = "zerow", "raspios-arm64-lite.img.xz" }, "armhf"},
		"short passphrase":   {func(s *Settings) { s.KeyPassphrase = "abc" }, "passphrase"},
		"country not a code": {func(s *Settings) { s.Wifi.Country = "India" }, "country"},
	} {
		t.Run(name, func(t *testing.T) {
			s := valid()
			tc.change(&s)
			if err := s.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	open := valid()
	open.Wifi.Password, open.WifiOpen = "", true
	if err := open.Validate(); err != nil {
		t.Errorf("open network rejected: %v", err)
	}
}

func TestFieldChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		check     func(string) error
		good, bad []string
	}{
		"hostname": {CheckHostname,
			[]string{"pi", "my-pi-4", "4b", strings.Repeat("a", 63)},
			[]string{"", "-pi", "pi-", "my pi", "pi.local", strings.Repeat("a", 64)}},
		"user": {CheckUser,
			[]string{"pi", "anoop", "a-b2"},
			[]string{"", "root", "Anoop", "2pac", "a_b", "www-data", strings.Repeat("a", 33)}},
		"ssid": {CheckSSID,
			[]string{"x", "caf\u00e9 🏠", strings.Repeat("a", 32)},
			[]string{"", strings.Repeat("a", 33), "two\nlines"}},
		"wifi password": {CheckWifiPassword,
			[]string{"12345678", strings.Repeat("a", 63), strings.Repeat("0f", 32), `q"u'o\t#e`},
			[]string{"", "1234567", strings.Repeat("a", 65), strings.Repeat("zz", 32), "pässword1"}},
		"country": {CheckCountry, []string{"US", "NO"}, []string{"", "us", "USA", "U1"}},
	} {
		for _, v := range tc.good {
			if err := tc.check(v); err != nil {
				t.Errorf("%s %q rejected: %v", name, v, err)
			}
		}
		for _, v := range tc.bad {
			if tc.check(v) == nil {
				t.Errorf("%s %q accepted", name, v)
			}
		}
	}
}

func TestSecretsComeFromTheEnvironment(t *testing.T) {
	s := valid()
	s.UserPassword, s.Wifi.Password = "", ""
	env := map[string]string{"RPI_WIFI_PASSWORD": "wifi-secret", "RPI_USER_PASSWORD": "user", "RPI_KEY_PASSPHRASE": "phrase"}
	s.ReadSecrets(func(k string) string { return env[k] })
	if s.Wifi.Password != "wifi-secret" || s.UserPassword != "user" || s.KeyPassphrase != "phrase" {
		t.Errorf("got %+v, wifi %+v", s, *s.Wifi)
	}
}

func TestKeyFile(t *testing.T) {
	s := Settings{Hostname: "mypi"}
	if got := s.KeyFile("/home/me"); got != "/home/me/.ssh/rpi_mypi" {
		t.Errorf("default = %q", got)
	}
	s.KeyPath = "~/keys/pi"
	if got := s.KeyFile("/home/me"); got != "/home/me/keys/pi" {
		t.Errorf("~ = %q", got)
	}
}
