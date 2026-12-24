package pi

import (
	"strings"
	"testing"
)

const (
	arm64 = "/img/2026-12-24-raspios-trixie-arm64-lite.img.xz"
	armhf = "/img/2026-12-24-raspios-trixie-armhf-lite.img.xz"
)

func find(t *testing.T, id string) Model {
	t.Helper()
	m, ok := Find(id)
	if !ok {
		t.Fatalf("no model %q", id)
	}
	return m
}

func TestOldBoardsRefuse64BitImages(t *testing.T) {
	for id, boots64 := range map[string]bool{"zero": false, "zerow": false, "zero2w": true, "4b": true, "5": true} {
		m := find(t, id)
		if got := m.CheckImage(arm64) == nil; got != boots64 {
			t.Errorf("%s with the 64-bit image: accepted = %v, want %v", id, got, boots64)
		}
		if err := m.CheckImage(armhf); err != nil {
			t.Errorf("%s with the 32-bit image: %v", id, err)
		}
		if err := m.CheckImage("/img/custom.img"); err != nil {
			t.Errorf("%s with an unknown image: %v", id, err)
		}
	}
	if err := find(t, "zerow").CheckImage(arm64); !strings.Contains(err.Error(), "armhf") {
		t.Errorf("err = %v, want it to name the right image", err)
	}
}

func TestWifiWarning(t *testing.T) {
	for _, tc := range []struct {
		id, ssid string
		warn     bool
	}{
		{"zero2w", "Home 5G", true}, {"zero2w", "home-5ghz", true}, {"zero2w", "Home", false}, {"zero2w", "Studio 54", false},
		{"4b", "Home 5G", false}, {"zero", "Home", true}, {"", "Home 5G", false},
	} {
		if got := find(t, tc.id).WifiWarning(tc.ssid); (got != "") != tc.warn {
			t.Errorf("%q on %q: warning = %q", tc.ssid, tc.id, got)
		}
	}
}

func TestUSB(t *testing.T) {
	if m := find(t, "zero2w"); !m.USBDefault || !strings.Contains(m.USBPort, "HDMI") || !strings.Contains(m.USBPort, "PWR IN") {
		t.Errorf("Zero 2 W: %+v, want USB on by default and the right port described", m)
	}
	if m := find(t, "4b"); m.USBDefault || m.USBPort == "" {
		t.Errorf("Pi 4: %+v, want USB offered but off", m)
	}
	if m := find(t, "3b"); m.USBPort != "" {
		t.Errorf("Pi 3B: %+v, has no port that can do this", m)
	}
}

func TestFind(t *testing.T) {
	if _, ok := Find("zero3"); ok {
		t.Error("unknown model found")
	}
	seen := map[string]bool{}
	for _, m := range Models {
		if seen[m.ID] || m.Name == "" {
			t.Errorf("duplicate or unnamed model: %+v", m)
		}
		seen[m.ID] = true
	}
}
