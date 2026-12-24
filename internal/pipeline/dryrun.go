package pipeline

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/anoopknayak/rpi-provision/internal/layout"
	"github.com/anoopknayak/rpi-provision/internal/system"
)

// DryRunner prints commands instead of running them. File contents are not
// printed, because they include the Wi-Fi password.
type DryRunner struct {
	Out   io.Writer
	Table layout.Table
}

func (d DryRunner) Run(_ context.Context, c system.Cmd) error {
	fmt.Fprintln(d.Out, c)
	if c.Name == "sfdisk" {
		if _, err := io.Copy(d.Out, c.Stdin); err != nil {
			return err
		}
	}
	if c.Stdout == nil {
		return nil
	}
	// Later steps parse these answers.
	answer := ""
	switch c.Name {
	case "lsblk":
		answer = `{"blockdevices":[]}`
	case "openssl":
		answer = "(password hash)"
	case "cat":
		id := d.Table.DiskID
		if filepath.Base(c.Args[len(c.Args)-1]) == "fstab" {
			answer = fmt.Sprintf("PARTUUID=%08x-01 /boot/firmware vfat defaults 0 2\nPARTUUID=%08[1]x-02 / ext4 defaults 0 1\n", id)
		} else {
			answer = fmt.Sprintf("root=PARTUUID=%08x-02 resize", id)
		}
	}
	_, err := io.WriteString(c.Stdout, answer)
	return err
}
