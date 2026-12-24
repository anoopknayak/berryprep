package bootcfg

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	oldID = 0x22d631a0
	newID = 0x0000beef

	// As shipped in the 2026-12-24 Lite image.
	stockCmdline = "console=serial0,115200 console=tty1 root=PARTUUID=22d631a0-02 rootfstype=ext4 fsck.repair=yes rootwait resize\n"
	stockFstab   = `proc            /proc           proc    defaults          0       0
PARTUUID=22d631a0-01  /boot/firmware  vfat    defaults          0       2
PARTUUID=22d631a0-02  /               ext4    defaults,noatime  0       1
`
)

func TestPatchCmdline(t *testing.T) {
	got, err := PatchCmdline(stockCmdline, oldID, newID, "US")
	if err != nil {
		t.Fatal(err)
	}
	want := "console=serial0,115200 console=tty1 root=PARTUUID=0000beef-02 rootfstype=ext4 fsck.repair=yes rootwait cfg80211.ieee80211_regdom=US\n"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestPatchCmdlineWithoutWifi(t *testing.T) {
	got, err := PatchCmdline(stockCmdline, oldID, newID, "")
	if err != nil || strings.Contains(got, "regdom") {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestPatchCmdlineReplacesAnExistingCountry(t *testing.T) {
	in := strings.TrimSpace(stockCmdline) + " cfg80211.ieee80211_regdom=GB"
	got, err := PatchCmdline(in, oldID, newID, "US")
	if err != nil || strings.Count(got, "regdom") != 1 || !strings.Contains(got, "regdom=US") {
		t.Errorf("got %q, %v", got, err)
	}
}

// A card with the wrong root ID would not boot, so guessing is not an option.
func TestPatchingRefusesUnknownFiles(t *testing.T) {
	if _, err := PatchCmdline("root=/dev/mmcblk0p2 rootwait", oldID, newID, "US"); err == nil {
		t.Error("cmdline without the image's root ID accepted")
	}
	if _, err := PatchFstab("PARTUUID=22d631a0-02 / ext4 defaults 0 1\n", oldID, newID, true); err == nil {
		t.Error("fstab without a boot entry accepted")
	}
}

func TestPatchFstab(t *testing.T) {
	got, err := PatchFstab(stockFstab, oldID, newID, true)
	if err != nil {
		t.Fatal(err)
	}
	mounts := map[string][]string{}
	for line := range strings.Lines(got) {
		f := strings.Fields(line)
		mounts[f[1]] = f
	}
	for path, id := range map[string]string{
		"/boot/firmware": "PARTUUID=0000beef-01", "/": "PARTUUID=0000beef-02", "/home": "PARTUUID=0000beef-03",
	} {
		if f := mounts[path]; len(f) != 6 || f[0] != id {
			t.Errorf("%s: %q, want source %s", path, f, id)
		}
	}
	whole, err := PatchFstab(stockFstab, oldID, newID, false)
	if err != nil || strings.Contains(whole, "/home") {
		t.Errorf("whole card: %q, %v", whole, err)
	}
}

func parseYAML(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := yaml.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v in:\n%s", err, raw)
	}
	return out
}

// dig walks nested maps and fails if a level is missing.
func dig(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, key := range path {
		m, ok := v.(map[string]any)
		if !ok || m[key] == nil {
			t.Fatalf("no %q in %v", key, v)
		}
		v = m[key]
	}
	return v
}

func TestNetworkConfigKeepsAwkwardNames(t *testing.T) {
	for _, ssid := range []string{
		`plain`, `My "Home" Net`, `it's # mine`, `caf\é 🏠`, `yes`, `0123`, `12:34`, `null`, ` padded `, `a: b`, `{x}`, `- list`,
	} {
		pass := "p" + ssid + "assword#1"
		raw, err := NetworkConfig(&Wifi{SSID: ssid, Password: pass, Country: "US"})
		if err != nil {
			t.Fatal(err)
		}
		wlan := dig(t, parseYAML(t, raw), "network", "wifis", "wlan0")
		if got := dig(t, wlan, "access-points", ssid, "password"); got != pass {
			t.Errorf("SSID %q: password came back as %q", ssid, got)
		}
		if got := dig(t, wlan, "regulatory-domain"); got != "US" {
			t.Errorf("country = %v", got)
		}
	}
}

// YAML 1.1, which cloud-init uses, reads a bare NO as false.
func TestNorwayStaysAString(t *testing.T) {
	raw, err := NetworkConfig(&Wifi{SSID: "fjord", Password: "password1", Country: "NO"})
	if err != nil || !strings.Contains(string(raw), `regulatory-domain: "NO"`) {
		t.Errorf("%v in:\n%s", err, raw)
	}
}

func TestNetworkConfigVariants(t *testing.T) {
	open, err := NetworkConfig(&Wifi{SSID: "cafe", Country: "DE", Hidden: true})
	if err != nil {
		t.Fatal(err)
	}
	ap := dig(t, parseYAML(t, open), "network", "wifis", "wlan0", "access-points", "cafe").(map[string]any)
	if _, has := ap["password"]; has || ap["hidden"] != true {
		t.Errorf("open hidden network = %v", ap)
	}

	wired, err := NetworkConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	network := dig(t, parseYAML(t, wired), "network").(map[string]any)
	if _, has := network["wifis"]; has {
		t.Error("Wi-Fi configured without being asked for")
	}
	dig(t, network, "ethernets", "eth0", "dhcp4")
}

var host = Host{
	Hostname: "mypi", Timezone: "Asia/Kolkata", User: "anoop",
	PasswordHash: "$6$salt$hash/with.chars", AuthorizedKey: "ssh-ed25519 AAAA anoop@mypi",
}

func TestUserData(t *testing.T) {
	raw, err := UserData(host)
	if err != nil {
		t.Fatal(err)
	}
	// cloud-init ignores the file without this exact first line.
	if !strings.HasPrefix(string(raw), "#cloud-config\n") {
		t.Fatalf("missing header:\n%s", raw)
	}
	doc := parseYAML(t, raw)
	for key, want := range map[string]any{
		"hostname": "mypi", "timezone": "Asia/Kolkata", "enable_ssh": true, "ssh_pwauth": false, "manage_etc_hosts": true,
	} {
		if doc[key] != want {
			t.Errorf("%s = %v, want %v", key, doc[key], want)
		}
	}
	user := dig(t, doc, "users").([]any)[0].(map[string]any)
	if user["name"] != "anoop" || user["passwd"] != host.PasswordHash || user["lock_passwd"] != false {
		t.Errorf("user = %v", user)
	}
	if keys := user["ssh_authorized_keys"].([]any); len(keys) != 1 || keys[0] != host.AuthorizedKey {
		t.Errorf("keys = %v", keys)
	}
	if groups := user["groups"].([]any); !slices.Contains(groups, "sudo") {
		t.Errorf("user is not in the sudo group: %v", groups)
	}
	if _, has := user["sudo"]; has {
		t.Error("passwordless sudo without being asked for")
	}
}

func TestPasswordlessSudoIsOptIn(t *testing.T) {
	h := host
	h.PasswordlessSudo = true
	raw, err := UserData(h)
	if err != nil {
		t.Fatal(err)
	}
	user := dig(t, parseYAML(t, raw), "users").([]any)[0].(map[string]any)
	if user["sudo"] != "ALL=(ALL) NOPASSWD:ALL" {
		t.Errorf("sudo = %v", user["sudo"])
	}
}

// Runs the first-boot cleanup exactly as cloud-init would, in a scratch root.
func TestCleanupRemovesSecrets(t *testing.T) {
	const python = "/usr/bin/python3"
	if exec.Command(python, "-c", "import yaml").Run() != nil {
		t.Skip("needs /usr/bin/python3 with PyYAML")
	}
	root := t.TempDir()
	pass := `s3cret "quoted" \ pass'word`
	network, err := NetworkConfig(&Wifi{SSID: "net", Password: pass, Country: "US"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := UserData(host)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"boot/firmware/network-config": string(network),
		"boot/firmware/user-data":      string(user),
		"var/log/cloud-init.log": "before\n{'password': " + `'s3cret "quoted" \\ pass\'word'` + "}\nraw " + pass +
			"\nyaml " + `"s3cret \"quoted\" \\ pass'word"` + "\nafter\n",
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// cloud-init keeps its log open, so the file must be edited in place.
	log, err := os.OpenFile(filepath.Join(root, "var/log/cloud-init.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	runcmd := dig(t, parseYAML(t, user), "runcmd").([]any)[0].([]any)
	if runcmd[0] != "python3" {
		t.Fatalf("runcmd = %v", runcmd)
	}
	for range 2 { // running twice must be harmless
		cmd := exec.Command(python, runcmd[1].(string), runcmd[2].(string))
		cmd.Env = append(os.Environ(), "CLEANUP_ROOT="+root)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if _, err := log.WriteString("later\n"); err != nil {
		t.Fatal(err)
	}

	for name := range files {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "hash/with") {
			t.Errorf("%s still holds a secret:\n%s", name, raw)
		}
		if name == "var/log/cloud-init.log" &&
			!(strings.HasPrefix(string(raw), "before\n") && strings.HasSuffix(string(raw), "after\nlater\n")) {
			t.Errorf("log damaged:\n%s", raw)
		}
	}
	rest, _ := os.ReadFile(filepath.Join(root, "boot/firmware/user-data"))
	if got := parseYAML(t, rest)["hostname"]; got != "mypi" {
		t.Errorf("user-data lost its other settings:\n%s", rest)
	}
}
