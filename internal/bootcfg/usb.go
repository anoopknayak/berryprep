package bootcfg

import (
	"fmt"
	"strings"
)

// USBAddress is the Pi's address on the USB cable, the same as with the
// image's own rpi-usb-gadget tool.
const USBAddress = "10.12.194.1"

const gadgetOverlay = "dtoverlay=dwc2,dr_mode=peripheral"

// PatchConfigTxt switches the USB port from host to device mode.
func PatchConfigTxt(text string) string {
	var b strings.Builder
	section := "[all]"
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if line == gadgetOverlay {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.TrimSpace(line)
		}
		b.WriteString(line + "\n")
	}
	if section != "[all]" {
		b.WriteString("\n[all]\n")
	}
	b.WriteString(gadgetOverlay + "\n")
	return b.String()
}

// File is a file for the root partition.
type File struct{ Path, Mode, Content string }

// USBFiles makes the Pi a USB network adapter from the first boot on.
//
// They have the effect of "rpi-usb-gadget on", which would need a finished
// first boot and a restart. The names of the module list and the profile are
// that tool's, so its status and off commands keep working. Its watcher, which
// can move the Pi to another address, is left off to keep the address fixed.
func USBFiles(diskID uint32) []File {
	mac := func(kind byte) string {
		return fmt.Sprintf("%02x:52:%02x:%02x:%02x:%02x", kind, byte(diskID>>24), byte(diskID>>16), byte(diskID>>8), byte(diskID))
	}
	return []File{
		{"/etc/modules-load.d/usb-gadget.conf", "644", "g_ether\n"},
		// The driver would otherwise pick new addresses on every boot, and the
		// PC would treat each one as a new network.
		{"/etc/modprobe.d/rpi-provision-usb.conf", "644",
			fmt.Sprintf("options g_ether host_addr=%s dev_addr=%s\n", mac(0x02), mac(0x12))},
		// A udev rule in the image tells NetworkManager to ignore such devices.
		{"/etc/NetworkManager/conf.d/90-usb-gadget.conf", "644",
			"[device-usb-gadget]\nmatch-device=interface-name:usb0\nmanaged=1\n"},
		{"/etc/NetworkManager/system-connections/usb-gadget-shared.nmconnection", "600", `[connection]
id=USB Gadget (shared)
type=ethernet
interface-name=usb0
autoconnect-priority=10

[ipv4]
method=shared
address1=` + USBAddress + `/28

[ipv6]
method=disabled
`},
		// Options without a value are not sent, so the PC keeps using its own
		// internet connection.
		{"/etc/NetworkManager/dnsmasq-shared.d/90-usb-gadget.conf", "644",
			"dhcp-option=tag:usb0,option:router\ndhcp-option=tag:usb0,option:dns-server\n"},
	}
}
