//go:build integration

// Package integration runs the whole pipeline on loop devices. It needs sudo:
//
//	sudo -v && go test -tags integration -v ./test/integration
//
// Set RPI_IMAGE to an absolute path to use a real image instead of a small
// generated one.
package integration

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anoopknayak/rpi-provision/internal/bootcfg"
	"github.com/anoopknayak/rpi-provision/internal/config"
	"github.com/anoopknayak/rpi-provision/internal/image"
	"github.com/anoopknayak/rpi-provision/internal/layout"
	"github.com/anoopknayak/rpi-provision/internal/pipeline"
	"github.com/anoopknayak/rpi-provision/internal/system"
)

const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

func sh(t *testing.T, script string, args ...string) string {
	t.Helper()
	out, err := exec.Command("bash", append([]string{"-euo", "pipefail", "-c", script, "sh"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// loopDevice attaches a sparse file, which stands in for the card.
func loopDevice(t *testing.T, size int64) string {
	t.Helper()
	if exec.Command("sudo", "-n", "true").Run() != nil {
		t.Fatal("needs sudo: run 'sudo -v' in this terminal first")
	}
	file := filepath.Join(t.TempDir(), "card")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(size), f.Close()); err != nil {
		t.Fatal(err)
	}
	dev := sh(t, `sudo -n losetup --find --show --partscan "$1"`, file)
	if !strings.HasPrefix(dev, "/dev/loop") {
		t.Fatalf("losetup returned %q", dev)
	}
	t.Cleanup(func() { sh(t, `sudo -n losetup --detach "$1"`, dev) })
	return dev
}

// smallImage has the structure of Raspberry Pi OS and the files we change.
func smallImage(t *testing.T) string {
	t.Helper()
	img := filepath.Join(t.TempDir(), "small.img")
	sh(t, `
		truncate -s 136M "$1"
		printf 'label: dos\nlabel-id: 0x22d631a0\nstart=16384, size=64MiB, type=c\nstart=147456, size=64MiB, type=83\n' | /usr/sbin/sfdisk --quiet "$1"
		dev=$(sudo -n losetup --find --show --partscan "$1")
		mnt=$(mktemp -d)
		trap 'sudo -n umount "$mnt" 2>/dev/null || true; sudo -n losetup --detach "$dev"; rmdir "$mnt"' EXIT
		udevadm settle
		sudo -n mkfs.vfat -F 32 "${dev}p1" >/dev/null
		sudo -n mkfs.ext4 -q "${dev}p2"
		sudo -n mount "${dev}p1" "$mnt"
		echo 'console=tty1 root=PARTUUID=22d631a0-02 rootwait resize' | sudo -n tee "$mnt/cmdline.txt" >/dev/null
		printf 'arm_boost=1\n[pi5]\ndtoverlay=nospi10\n' | sudo -n tee "$mnt/config.txt" >/dev/null
		sudo -n umount "$mnt"
		sudo -n mount "${dev}p2" "$mnt"
		sudo -n mkdir -p "$mnt/etc" "$mnt/home/pi"
		printf 'PARTUUID=22d631a0-01 /boot/firmware vfat defaults 0 2\nPARTUUID=22d631a0-02 / ext4 defaults,noatime 0 1\n' | sudo -n tee "$mnt/etc/fstab" >/dev/null
		echo hello | sudo -n tee "$mnt/home/pi/.bashrc" >/dev/null
		sudo -n chown -R 1000:1000 "$mnt/home/pi"
		sudo -n chmod 700 "$mnt/home/pi"
	`, img)
	sh(t, `xz -0 "$1"`, img)
	return img + ".xz"
}

func TestProvisionLoopDevice(t *testing.T) {
	path := os.Getenv("RPI_IMAGE")
	if path == "" {
		path = smallImage(t)
	}
	const cardSize = 12 * gib
	dev := loopDevice(t, cardSize)
	runner := system.Exec{}

	table, err := image.Table(t.Context(), runner, path)
	if err != nil {
		t.Fatal(err)
	}
	size, err := image.Size(t.Context(), runner, path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := layout.New(table, cardSize, layout.Choice{SeparateHome: true, Root: 8 * gib})
	if err != nil {
		t.Fatal(err)
	}
	const diskID = 0x0badcafe
	job := pipeline.Job{
		Disk: dev, DiskBytes: cardSize, Erase: config.EraseQuick,
		Image: path, ImageBytes: size, Table: table, Plan: plan, DiskID: diskID,
		Host:         bootcfg.Host{Hostname: "looptest", Timezone: "UTC", User: "tester", AuthorizedKey: "ssh-ed25519 AAAA test"},
		UserPassword: "correct horse", Wifi: &bootcfg.Wifi{SSID: "Loop 'Net'", Password: "password1", Country: "US"},
		USBSSH: true,
	}
	last := ""
	p := pipeline.Pipeline{Runner: runner, Report: func(e pipeline.Event) {
		if e.Title != last {
			last = e.Title
			t.Logf("step %d/%d: %s", e.Step, e.Steps, e.Title)
		}
	}}
	if err := p.Provision(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	if mounts := sh(t, `lsblk -nro MOUNTPOINTS "$1"`, dev); mounts != "" {
		t.Errorf("left mounted: %s", mounts)
	}
	dump := sh(t, `sudo -n sfdisk --dump "$1" | tr -d ' '`, dev)
	for _, e := range []layout.Extent{plan.Boot, plan.Root, plan.Home} {
		if want := fmt.Sprintf("start=%d,size=%d,", e.Start, e.Sectors); !strings.Contains(dump, want) {
			t.Errorf("%q missing from:\n%s", want, dump)
		}
	}
	for n := 1; n <= 3; n++ {
		if got, want := sh(t, `sudo -n blkid -p -s PART_ENTRY_UUID -o value "$1"`, fmt.Sprintf("%sp%d", dev, n)), fmt.Sprintf("%08x-%02d", diskID, n); got != want {
			t.Errorf("partition %d has PARTUUID %s, want %s", n, got, want)
		}
	}
	sh(t, `sudo -n e2fsck -fn "$1"`, dev+"p3")

	mnt := t.TempDir()
	view := func(n int, script string) string {
		t.Helper()
		return sh(t, `sudo -n mount -o ro "$1" "$2"; trap 'sudo -n umount "$2"' EXIT; cd "$2"; `+script+`; cd /`, fmt.Sprintf("%sp%d", dev, n), mnt)
	}
	if got := view(1, `tail -n 1 config.txt`); got != "dtoverlay=dwc2,dr_mode=peripheral" {
		t.Errorf("config.txt ends in %q", got)
	}
	if got := view(2, `sudo -n stat -c '%a %u:%g' etc/NetworkManager/system-connections/usb-gadget-shared.nmconnection; cat etc/modules-load.d/usb-gadget.conf`); got != "600 0:0\ng_ether" {
		t.Errorf("USB profile and module = %q", got)
	}
	boot := view(1, `cat cmdline.txt user-data network-config`)
	for _, want := range []string{"root=PARTUUID=0badcafe-02", "cfg80211.ieee80211_regdom=US", "#cloud-config", `name: "tester"`, "$6$", `"Loop 'Net'"`} {
		if !strings.Contains(boot, want) {
			t.Errorf("boot files lack %q:\n%s", want, boot)
		}
	}
	if strings.Contains(boot, " resize") {
		t.Error("the image would still grow root over the home partition")
	}
	root := view(2, `cat etc/fstab etc/systemd/system/cloud-init-main.service.d/50-home.conf`)
	for _, want := range []string{"PARTUUID=0badcafe-01", "PARTUUID=0badcafe-02", "PARTUUID=0badcafe-03  /home", "RequiresMountsFor=/home"} {
		if !strings.Contains(root, want) {
			t.Errorf("root files lack %q:\n%s", want, root)
		}
	}
	if home := view(3, `sudo -n stat -c '%a %u:%g' pi; sudo -n ls -A pi`); !strings.HasPrefix(home, "700 1000:1000") || !strings.Contains(home, ".bashrc") {
		t.Errorf("home partition: %q", home)
	}
}

func TestFormatLoopDevice(t *testing.T) {
	const size = 256 * mib
	dev := loopDevice(t, size)
	job := pipeline.Job{Disk: dev, DiskBytes: size, Erase: config.EraseFull}
	if err := (pipeline.Pipeline{Runner: system.Exec{}}).Format(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, `sudo -n blkid -p -s TYPE -s LABEL -o value "$1" | sort | xargs`, dev+"p1"); got != "SDCARD vfat" {
		t.Errorf("filesystem = %q, want an empty FAT32 card", got)
	}
}
