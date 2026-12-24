package bootcfg

import (
	"regexp"
	"strings"
	"testing"
)

const overlay = "dtoverlay=dwc2,dr_mode=peripheral"

func TestPatchConfigTxt(t *testing.T) {
	for name, in := range map[string]string{
		"stock ending":          "arm_boost=1\n\n[pi5]\ndtoverlay=nospi10\n\n[all]\n",
		"no newline at the end": "arm_boost=1\n[all]",
		"ends in a filter":      "arm_boost=1\n[pi5]\ndtoverlay=nospi10\n",
		"already present":       "[pi5]\n" + overlay + "\n[all]\n" + overlay + "\n",
		"empty":                 "",
	} {
		t.Run(name, func(t *testing.T) {
			got := PatchConfigTxt(in)
			if strings.Count(got, overlay) != 1 {
				t.Fatalf("want the overlay exactly once:\n%s", got)
			}
			// A line under [pi5] would be ignored on every other board.
			before, _, _ := strings.Cut(got, overlay+"\n")
			sections := regexp.MustCompile(`(?m)^\[.*\]$`).FindAllString(before, -1)
			if len(sections) > 0 && sections[len(sections)-1] != "[all]" {
				t.Errorf("overlay only applies to %s:\n%s", sections[len(sections)-1], got)
			}
			for line := range strings.Lines(in) {
				if l := strings.TrimSpace(line); l != overlay && !strings.Contains(got, l) {
					t.Errorf("lost line %q", l)
				}
			}
		})
	}
}

func TestUSBFiles(t *testing.T) {
	files := map[string]File{}
	for _, f := range USBFiles(0x0badcafe) {
		files[f.Path] = f
	}
	contents := func(path string) string {
		t.Helper()
		f, ok := files[path]
		if !ok {
			t.Fatalf("no %s in %v", path, files)
		}
		return f.Content
	}

	if got := contents("/etc/modules-load.d/usb-gadget.conf"); got != "g_ether\n" {
		t.Errorf("module list = %q", got) // rpi-usb-gadget reads this file as its on/off state
	}

	const profile = "/etc/NetworkManager/system-connections/usb-gadget-shared.nmconnection"
	for _, want := range []string{"id=USB Gadget (shared)\n", "interface-name=usb0\n", "method=shared\n", "address1=" + USBAddress + "/28\n"} {
		if !strings.Contains(contents(profile), want) {
			t.Errorf("profile lacks %q:\n%s", want, contents(profile))
		}
	}
	if files[profile].Mode != "600" {
		t.Errorf("profile mode = %q; NetworkManager ignores profiles others can read", files[profile].Mode)
	}

	// The image marks USB gadget interfaces as unmanaged.
	if got := contents("/etc/NetworkManager/conf.d/90-usb-gadget.conf"); !strings.Contains(got, "match-device=interface-name:usb0\nmanaged=1\n") {
		t.Errorf("NetworkManager would leave usb0 alone:\n%s", got)
	}

	// Without this the PC could send its internet traffic to the Pi.
	dhcp := contents("/etc/NetworkManager/dnsmasq-shared.d/90-usb-gadget.conf")
	for _, want := range []string{"dhcp-option=tag:usb0,option:router\n", "dhcp-option=tag:usb0,option:dns-server\n"} {
		if !strings.Contains(dhcp, want) {
			t.Errorf("DHCP settings lack %q:\n%s", want, dhcp)
		}
	}
}

// Changing addresses would make Windows see a new network after every boot.
func TestUSBAddressesAreStableAndUnique(t *testing.T) {
	macs := func(id uint32) (host, dev string) {
		t.Helper()
		for _, f := range USBFiles(id) {
			if m := regexp.MustCompile(`^options g_ether host_addr=(\S+) dev_addr=(\S+)\n$`).FindStringSubmatch(f.Content); m != nil {
				return m[1], m[2]
			}
		}
		t.Fatal("no fixed addresses")
		return "", ""
	}
	host, dev := macs(0x0badcafe)
	for _, mac := range []string{host, dev} {
		// Second hex digit 2: locally administered, not multicast.
		if !regexp.MustCompile(`^[0-9a-f]2(:[0-9a-f]{2}){5}$`).MatchString(mac) {
			t.Errorf("bad address %q", mac)
		}
	}
	otherHost, otherDev := macs(0x0badcaff)
	if host == dev || host == otherHost || dev == otherDev {
		t.Errorf("addresses clash: %s %s %s %s", host, dev, otherHost, otherDev)
	}
}
