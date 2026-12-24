package device

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wslDisks(t *testing.T) map[string]Disk {
	t.Helper()
	raw, err := os.ReadFile("testdata/lsblk-wsl.json")
	if err != nil {
		t.Fatal(err)
	}
	disks, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Disk{}
	for _, d := range disks {
		byName[d.Name] = d
	}
	return byName
}

func TestOnlyTheCardIsOffered(t *testing.T) {
	var all []Disk
	for _, d := range wslDisks(t) {
		all = append(all, d)
	}
	got := Candidates(all)
	if len(got) != 1 || got[0].Path != "/dev/sde" {
		t.Fatalf("candidates = %+v, want only /dev/sde", got)
	}
}

func TestRefusalReasons(t *testing.T) {
	disks := wslDisks(t)
	card := disks["sde"]

	mounted := card
	mounted.Partitions = []Partition{{Path: "/dev/sde1", Mountpoints: []string{"/media/me/bootfs"}}}
	readOnly := card
	readOnly.ReadOnly = true
	fixedUSB := card
	fixedUSB.Removable = false

	tests := map[string]struct {
		disk Disk
		want string
	}{
		"WSL root disk":     {disks["sdd"], "not a USB"},
		"swap disk":         {disks["sdc"], "not a USB"},
		"empty reader slot": {disks["sdf"], "no card"},
		"mounted card":      {mounted, "/media/me/bootfs"},
		"write-protected":   {readOnly, "read-only"},
		"USB hard drive":    {fixedUSB, "not removable"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.disk.Refusal(); !strings.Contains(got, tc.want) {
				t.Errorf("Refusal() = %q, want it to mention %q", got, tc.want)
			}
		})
	}
	if got := card.Refusal(); got != "" {
		t.Errorf("card refused: %q", got)
	}
}

// Encrypted or LVM volumes hang below partitions in lsblk output.
func TestMountsBelowPartitionsAreSeen(t *testing.T) {
	disks, err := Parse([]byte(`{"blockdevices":[{"name":"sdx","path":"/dev/sdx","size":64000000000,
		"type":"disk","tran":"usb","rm":true,"ro":false,"mountpoints":[null],"children":[
		{"name":"sdx1","path":"/dev/sdx1","size":1,"type":"part","mountpoints":[null],"children":[
		{"name":"secret","path":"/dev/mapper/secret","size":1,"type":"crypt","mountpoints":["/secret"]}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := disks[0].Refusal(); !strings.Contains(got, "/secret") {
		t.Errorf("Refusal() = %q, want it to mention /secret", got)
	}
}

func TestBlank(t *testing.T) {
	card := wslDisks(t)["sde"]
	if card.Blank() {
		t.Error("card with two partitions reported blank")
	}
	wholeDiskFS := Disk{FSType: "exfat"}
	if wholeDiskFS.Blank() {
		t.Error("card with an unpartitioned filesystem reported blank")
	}
	if !(Disk{}).Blank() {
		t.Error("empty card not reported blank")
	}
}

func TestSameDetectsAChangedDevice(t *testing.T) {
	card := wslDisks(t)["sde"]
	card.ID = "usb-Lexar_RW310-0:0"
	if err := Same(card, card); err != nil {
		t.Errorf("unchanged card: %v", err)
	}
	changes := map[string]func(*Disk){
		"other device behind the same letter": func(d *Disk) { d.ID = "usb-Backup_Drive-0:0" },
		"other card size":                     func(d *Disk) { d.Size++ },
		"other card, same reader and size":    func(d *Disk) { d.TableID = "deadbeef" },
		"mounted meanwhile":                   func(d *Disk) { d.Mountpoints = []string{"/mnt"} },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			now := card
			change(&now)
			if Same(card, now) == nil {
				t.Error("change not detected")
			}
		})
	}
}

func TestStableIDs(t *testing.T) {
	dir := t.TempDir()
	for name, target := range map[string]string{
		"usb-Lexar_RW310-0:0":       "../../sde",
		"usb-Lexar_RW310-0:0-part1": "../../sde1",
		"wwn-0x6002":                "../../sdd",
		"scsi-36002":                "../../sdd",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	got := stableIDs(dir)
	if got["sde"] != "usb-Lexar_RW310-0:0" {
		t.Errorf("sde = %q", got["sde"])
	}
	if got["sdd"] != "scsi-36002" {
		t.Errorf("sdd = %q, want the first name alphabetically", got["sdd"])
	}
}

func TestFind(t *testing.T) {
	disks := []Disk{{Name: "sde", Path: "/dev/sde", ID: "usb-A"}, {Name: "sdf", Path: "/dev/sdf", ID: "usb-B"}}
	for _, name := range []string{"sde", "/dev/sde", "usb-A", "/dev/disk/by-id/usb-A"} {
		if d, err := Find(disks, name); err != nil || d.Path != "/dev/sde" {
			t.Errorf("Find(%q) = %v, %v", name, d.Path, err)
		}
	}
	if _, err := Find(disks, "/dev/sde1"); err == nil {
		t.Error("a partition was accepted as a disk")
	}
}

func TestPartitionPath(t *testing.T) {
	for disk, want := range map[string]string{
		"/dev/sde":     "/dev/sde2",
		"/dev/mmcblk0": "/dev/mmcblk0p2",
		"/dev/loop7":   "/dev/loop7p2",
	} {
		if got := PartitionPath(disk, 2); got != want {
			t.Errorf("PartitionPath(%q, 2) = %q, want %q", disk, got, want)
		}
	}
}
