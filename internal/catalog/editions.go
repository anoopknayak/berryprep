// Package catalog finds, downloads and keeps official Raspberry Pi OS images.
package catalog

import (
	"fmt"
	"strings"
	"time"
)

// Edition is one kind of image that Raspberry Pi publishes. Which versions of
// it exist is always looked up.
type Edition struct {
	ID, Name string

	series string // directory on the download server
	suffix string // end of the image's name, before .img.xz
}

// Editions is in the order it is offered.
var Editions = []Edition{
	{"lite-arm64", "Raspberry Pi OS Lite (64-bit)", "raspios_lite_arm64", "-arm64-lite"},
	{"desktop-arm64", "Raspberry Pi OS Desktop (64-bit)", "raspios_arm64", "-arm64"},
	{"full-arm64", "Raspberry Pi OS Full (64-bit)", "raspios_full_arm64", "-arm64-full"},
	{"lite-armhf", "Raspberry Pi OS Lite (32-bit)", "raspios_lite_armhf", "-armhf-lite"},
	{"desktop-armhf", "Raspberry Pi OS Desktop (32-bit)", "raspios_armhf", "-armhf"},
	{"full-armhf", "Raspberry Pi OS Full (32-bit)", "raspios_full_armhf", "-armhf-full"},
}

// Listing is an edition with its available versions, newest first.
type Listing struct {
	Edition
	Versions []string // release dates such as 2026-12-24
}

func Find(id string) (Edition, bool) {
	for _, e := range Editions {
		if e.ID == id {
			return e, true
		}
	}
	return Edition{}, false
}

// IDs lists the names accepted on the command line.
func IDs() string {
	var ids []string
	for _, e := range Editions {
		ids = append(ids, e.ID)
	}
	return strings.Join(ids, ", ")
}

const (
	// Latest stands for the newest version at the time of the run.
	Latest = "latest"
	// Oldest is the first release that is set up through cloud-init. Earlier
	// ones would ignore the settings.
	Oldest = "2025-11-24"
)

// CheckVersion accepts Latest or a release date that can be supported. It does
// not know whether that release exists.
func CheckVersion(v string) error {
	if v == Latest {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, v); err != nil {
		return fmt.Errorf("unknown version %q: use %s or a release date such as 2026-12-24", v, Latest)
	}
	if v < Oldest {
		return fmt.Errorf("version %s is too old: releases before %s do not use cloud-init and would ignore the settings", v, Oldest)
	}
	return nil
}
