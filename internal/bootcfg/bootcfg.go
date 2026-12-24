// Package bootcfg produces the files that configure Raspberry Pi OS on first boot.
package bootcfg

import (
	_ "embed"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

//go:embed cleanup.py
var cleanup string

// cloud-init must not create the user's files before /home is mounted, or they
// end up hidden underneath the mount.
const (
	HomeDropInPath = "/etc/systemd/system/cloud-init-main.service.d/50-home.conf"
	HomeDropIn     = "[Unit]\nRequiresMountsFor=/home\n"
)

const regdom = "cfg80211.ieee80211_regdom="

func partUUID(diskID uint32, n int) string { return fmt.Sprintf("PARTUUID=%08x-%02d", diskID, n) }

// PatchCmdline points the kernel at the new disk ID and sets the Wi-Fi country.
// It drops "resize", which would grow root over the home partition; the flag's
// other job, giving the card its own disk ID, is done by the partition step.
func PatchCmdline(line string, oldID, newID uint32, country string) (string, error) {
	oldRoot := "root=" + partUUID(oldID, 2)
	var out []string
	found := false
	for _, word := range strings.Fields(line) {
		switch {
		case word == "resize" || strings.HasPrefix(word, regdom):
			continue
		case strings.EqualFold(word, oldRoot):
			word = "root=" + partUUID(newID, 2)
			found = true
		}
		out = append(out, word)
	}
	if !found {
		return "", fmt.Errorf("cmdline.txt does not contain %s", oldRoot)
	}
	if country != "" {
		out = append(out, regdom+country)
	}
	return strings.Join(out, " ") + "\n", nil
}

// PatchFstab updates the disk ID and adds /home if it has its own partition.
func PatchFstab(text string, oldID, newID uint32, home bool) (string, error) {
	for n := 1; n <= 2; n++ {
		if !strings.Contains(text, partUUID(oldID, n)) {
			return "", fmt.Errorf("fstab does not contain %s", partUUID(oldID, n))
		}
		text = strings.ReplaceAll(text, partUUID(oldID, n), partUUID(newID, n))
	}
	if home {
		text = strings.TrimRight(text, "\n") + "\n" +
			partUUID(newID, 3) + "  /home           ext4    defaults,noatime  0       2\n"
	}
	return text, nil
}

// str is always written in double quotes. cloud-init reads YAML 1.1, where bare
// words such as NO or 12:34 are not strings.
type str string

func (s str) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: string(s)}, nil
}

type Wifi struct {
	SSID, Password, Country string
	Hidden                  bool
}

type accessPoint struct {
	Password str  `yaml:"password,omitempty"`
	Hidden   bool `yaml:"hidden,omitempty"`
}

type wifiCard struct {
	DHCP4        bool                `yaml:"dhcp4"`
	Optional     bool                `yaml:"optional"`
	Country      str                 `yaml:"regulatory-domain"`
	AccessPoints map[str]accessPoint `yaml:"access-points"`
}

type wired struct {
	DHCP4    bool `yaml:"dhcp4"`
	Optional bool `yaml:"optional"`
}

type network struct {
	Version   int                 `yaml:"version"`
	Ethernets map[string]wired    `yaml:"ethernets"`
	Wifis     map[string]wifiCard `yaml:"wifis,omitempty"`
}

// NetworkConfig always enables Ethernet, and Wi-Fi if w is not nil.
func NetworkConfig(w *Wifi) ([]byte, error) {
	n := network{Version: 2, Ethernets: map[string]wired{"eth0": {DHCP4: true, Optional: true}}}
	if w != nil {
		n.Wifis = map[string]wifiCard{"wlan0": {
			DHCP4: true, Optional: true, Country: str(w.Country),
			AccessPoints: map[str]accessPoint{str(w.SSID): {Password: str(w.Password), Hidden: w.Hidden}},
		}}
	}
	return yaml.Marshal(map[string]network{"network": n})
}

type Host struct {
	Hostname, Timezone string
	User, PasswordHash string
	AuthorizedKey      string
	PasswordlessSudo   bool
}

type user struct {
	Name           str      `yaml:"name"`
	Groups         []string `yaml:"groups"`
	Shell          string   `yaml:"shell"`
	LockPasswd     bool     `yaml:"lock_passwd"`
	Passwd         str      `yaml:"passwd"`
	AuthorizedKeys []str    `yaml:"ssh_authorized_keys"`
	Sudo           string   `yaml:"sudo,omitempty"`
}

type userData struct {
	Hostname       str        `yaml:"hostname"`
	ManageEtcHosts bool       `yaml:"manage_etc_hosts"`
	Timezone       str        `yaml:"timezone,omitempty"`
	Users          []user     `yaml:"users"`
	EnableSSH      bool       `yaml:"enable_ssh"`
	SSHPwauth      bool       `yaml:"ssh_pwauth"`
	RunCmd         [][]string `yaml:"runcmd"`
}

// The image's own default groups for its first user.
var groups = []string{"adm", "dialout", "cdrom", "audio", "users", "sudo", "video", "games",
	"plugdev", "input", "gpio", "spi", "i2c", "netdev", "render"}

func UserData(h Host) ([]byte, error) {
	u := user{
		Name: str(h.User), Groups: groups, Shell: "/bin/bash",
		Passwd: str(h.PasswordHash), AuthorizedKeys: []str{str(h.AuthorizedKey)},
	}
	if h.PasswordlessSudo {
		u.Sudo = "ALL=(ALL) NOPASSWD:ALL"
	}
	body, err := yaml.Marshal(userData{
		Hostname: str(h.Hostname), ManageEtcHosts: true, Timezone: str(h.Timezone),
		Users: []user{u}, EnableSSH: true,
		RunCmd: [][]string{{"python3", "-c", cleanup}},
	})
	return append([]byte("#cloud-config\n"), body...), err
}
