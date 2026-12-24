// Package device finds SD cards and refuses every disk that is not clearly one.
package device

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/anoopknayak/rpi-provision/internal/system"
)

const byIDDir = "/dev/disk/by-id"

type Partition struct {
	Path, FSType, Label string
	Size                int64
	Mountpoints         []string // includes everything stacked on the partition
}

type Disk struct {
	Name, Path, ID        string // ID is the stable /dev/disk/by-id name
	Vendor, Model, Serial string
	Transport             string
	Size                  int64
	Removable, ReadOnly   bool
	FSType, TableType     string
	TableID               string
	Mountpoints           []string
	Partitions            []Partition
}

type node struct {
	Name, Path, Type      string
	Size                  int64
	Tran                  string
	RM, RO                bool
	Vendor, Model, Serial string
	FSType, Label         string
	PTType, PTUUID        string
	Mountpoints           []*string
	Children              []node
}

func (n node) mounts() []string {
	var out []string
	for _, m := range n.Mountpoints {
		if m != nil {
			out = append(out, *m)
		}
	}
	for _, c := range n.Children {
		out = append(out, c.mounts()...)
	}
	return out
}

// Discover lists all disks, including the ones that must not be written.
func Discover(ctx context.Context, r system.Runner) ([]Disk, error) {
	out, err := system.Output(ctx, r, system.Cmd{Name: "lsblk", Args: []string{"--json", "--bytes", "--output",
		"NAME,PATH,SIZE,TYPE,TRAN,RM,RO,VENDOR,MODEL,SERIAL,FSTYPE,LABEL,PTTYPE,PTUUID,MOUNTPOINTS"}})
	if err != nil {
		return nil, err
	}
	disks, err := Parse(out)
	if err != nil {
		return nil, err
	}
	ids := stableIDs(byIDDir)
	for i := range disks {
		disks[i].ID = ids[disks[i].Name]
	}
	return disks, nil
}

// Parse reads the JSON printed by lsblk --json --bytes.
func Parse(raw []byte) ([]Disk, error) {
	var out struct{ BlockDevices []node }
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("reading lsblk output: %w", err)
	}
	var disks []Disk
	for _, n := range out.BlockDevices {
		if n.Type != "disk" {
			continue
		}
		d := Disk{
			Name: n.Name, Path: n.Path,
			Vendor: strings.TrimSpace(n.Vendor), Model: strings.TrimSpace(n.Model), Serial: n.Serial,
			Transport: n.Tran, Size: n.Size, Removable: n.RM, ReadOnly: n.RO,
			FSType: n.FSType, TableType: n.PTType, TableID: n.PTUUID,
		}
		n.Children, d.Partitions = nil, partitions(n.Children)
		d.Mountpoints = n.mounts()
		disks = append(disks, d)
	}
	return disks, nil
}

// Mounts lists where a disk or its partitions are mounted right now.
func Mounts(ctx context.Context, r system.Runner, disk string) ([]string, error) {
	raw, err := system.Output(ctx, r, system.Cmd{Name: "lsblk", Args: []string{"--json", "--output", "PATH,MOUNTPOINTS", disk}})
	if err != nil {
		return nil, err
	}
	var out struct{ BlockDevices []node }
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("reading lsblk output: %w", err)
	}
	return node{Children: out.BlockDevices}.mounts(), nil
}

// partitions lists the direct children; volumes stacked on them only add mounts.
func partitions(nodes []node) []Partition {
	var out []Partition
	for _, n := range nodes {
		out = append(out, Partition{Path: n.Path, FSType: n.FSType, Label: n.Label, Size: n.Size, Mountpoints: n.mounts()})
	}
	return out
}

// stableIDs maps kernel names to their first by-id link.
func stableIDs(dir string) map[string]string {
	ids := map[string]string{}
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return ids
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if name := filepath.Base(target); ids[name] == "" {
			ids[name] = e.Name()
		}
	}
	return ids
}

// Refusal says why a disk must not be written, or "" if it may be.
func (d Disk) Refusal() string {
	switch mounts := d.AllMountpoints(); {
	case d.Transport != "usb":
		return "not a USB device"
	case !d.Removable:
		return "not removable media"
	case d.Size == 0:
		return "no card inserted"
	case d.ReadOnly:
		return "read-only (check the card's lock switch)"
	case len(mounts) > 0:
		return "in use, mounted at " + strings.Join(mounts, ", ")
	}
	return ""
}

func (d Disk) AllMountpoints() []string {
	mounts := append([]string(nil), d.Mountpoints...)
	for _, p := range d.Partitions {
		mounts = append(mounts, p.Mountpoints...)
	}
	return mounts
}

// Blank reports whether the disk has neither partitions nor a filesystem.
func (d Disk) Blank() bool {
	return len(d.Partitions) == 0 && d.FSType == "" && d.TableType == ""
}

func (d Disk) Title() string {
	return strings.TrimSpace(d.Vendor + " " + d.Model)
}

func Candidates(disks []Disk) []Disk {
	var out []Disk
	for _, d := range disks {
		if d.Refusal() == "" {
			out = append(out, d)
		}
	}
	return out
}

// Same fails if the disk now found is not the one that was confirmed. Drive
// letters move and cards get swapped, so it compares identity and contents.
func Same(confirmed, now Disk) error {
	if confirmed.ID != now.ID || confirmed.Serial != now.Serial ||
		confirmed.Size != now.Size || confirmed.TableID != now.TableID {
		return errors.New("the device changed since you confirmed it")
	}
	if why := now.Refusal(); why != "" {
		return fmt.Errorf("%s: %s", now.Path, why)
	}
	return nil
}

// Find accepts a kernel name, a device path or a by-id name.
func Find(disks []Disk, name string) (Disk, error) {
	for _, d := range disks {
		if name == d.Name || name == d.Path || d.ID != "" && (name == d.ID || name == filepath.Join(byIDDir, d.ID)) {
			return d, nil
		}
	}
	return Disk{}, fmt.Errorf("no disk named %q", name)
}

func PartitionPath(disk string, n int) string {
	if last := disk[len(disk)-1]; last >= '0' && last <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}
