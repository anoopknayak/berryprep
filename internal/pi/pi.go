// Package pi knows what the different Raspberry Pi models can do.
package pi

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

type Model struct {
	ID, Name string

	only32Bit bool
	only24GHz bool
	noWifi    bool

	// USBPort describes the port that can act as a USB network adapter. It is
	// empty if there is none.
	USBPort string
	// USBDefault is set where a USB cable is the obvious way to connect.
	USBDefault bool
}

const (
	zeroPort = "the micro-USB port nearest the HDMI connector, not PWR IN"
	usbC     = "the USB-C port, which also powers the Pi"
)

// Models is in the order it is offered. The last one skips all checks.
var Models = []Model{
	{ID: "5", Name: "Raspberry Pi 5", USBPort: usbC},
	{ID: "500", Name: "Raspberry Pi 500", USBPort: usbC},
	{ID: "4b", Name: "Raspberry Pi 4 Model B", USBPort: usbC},
	{ID: "400", Name: "Raspberry Pi 400"},
	{ID: "3b+", Name: "Raspberry Pi 3 Model B+"},
	{ID: "3b", Name: "Raspberry Pi 3 Model B", only24GHz: true},
	{ID: "zero2w", Name: "Raspberry Pi Zero 2 W", only24GHz: true, USBPort: zeroPort, USBDefault: true},
	{ID: "zerow", Name: "Raspberry Pi Zero W", only32Bit: true, only24GHz: true, USBPort: zeroPort, USBDefault: true},
	{ID: "zero", Name: "Raspberry Pi Zero", only32Bit: true, noWifi: true, USBPort: zeroPort, USBDefault: true},
	{ID: "", Name: "Another model"},
}

func Find(id string) (Model, bool) {
	for _, m := range Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// IDs lists the names accepted in a config file.
func IDs() string {
	var ids []string
	for _, m := range Models {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return strings.Join(ids, ", ")
}

// CheckImage fails if the image is known not to boot on this model.
func (m Model) CheckImage(path string) error {
	if m.only32Bit && strings.Contains(filepath.Base(path), "-arm64") {
		return fmt.Errorf("the %s cannot run this 64-bit image: use the 32-bit (armhf) one", m.Name)
	}
	return nil
}

var fiveGHz = regexp.MustCompile(`(?i)\b5\s?g(hz)?\b`)

// WifiNote says which networks the model can join, or "" if all are fine.
func (m Model) WifiNote() string {
	switch {
	case m.noWifi:
		return fmt.Sprintf("The %s has no Wi-Fi.", m.Name)
	case m.only24GHz:
		return fmt.Sprintf("The %s only joins 2.4 GHz networks.", m.Name)
	}
	return ""
}

// WifiWarning is not empty if the model probably cannot join the network.
func (m Model) WifiWarning(ssid string) string {
	switch {
	case m.noWifi:
		return m.WifiNote()
	case m.only24GHz && fiveGHz.MatchString(ssid):
		return fmt.Sprintf("%q may be a 5 GHz network. %s", ssid, m.WifiNote())
	}
	return ""
}
