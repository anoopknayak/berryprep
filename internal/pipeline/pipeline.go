// Package pipeline writes the card: erase, flash, verify, partition, configure.
package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/image"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/system"
)

// Tools are the commands the pipeline needs.
var Tools = []string{"sudo", "lsblk", "dd", "xz", "wipefs", "sfdisk", "udevadm", "mkfs.ext4", "mkfs.vfat",
	"mount", "umount", "openssl", "tee", "cp", "mkdir", "chmod", "sync"}

// ErrIncomplete marks failures after the first write to the card.
var ErrIncomplete = errors.New("the card is incomplete and must be flashed again")

// ErrDamaged marks an image that does not match its checksum.
var ErrDamaged = errors.New("the image is damaged or not what was published")

// Job is everything needed to write one card.
type Job struct {
	Disk       string
	DiskBytes  int64
	Partitions []string // existing ones, to be erased
	Blank      bool
	Erase      config.Erase

	Image      string
	SHA256     string // empty: not checked
	ImageBytes int64  // uncompressed; with Fetch only an estimate
	Table      layout.Table
	// Fetch puts the image at Image. Nil: it is already there.
	Fetch func(ctx context.Context, progress func(done, total int64)) error

	Plan         layout.Plan
	DiskID       uint32
	Host         bootcfg.Host // PasswordHash is filled in from UserPassword
	UserPassword string
	Wifi         *bootcfg.Wifi
	USBSSH       bool
}

// Event is one progress update. Total is 0 for steps without a percentage.
type Event struct {
	Title       string
	Step, Steps int
	Done, Total int64
}

type Pipeline struct {
	Runner  system.Runner
	Report  func(Event)                 // optional
	Recheck func(context.Context) error // optional, last look at the device before writing
	DryRun  bool                        // Runner does not move any data
}

type step struct {
	title string
	run   func(ctx context.Context, progress func(done, total int64)) error
}

// Provision installs and configures the image.
func (p Pipeline) Provision(ctx context.Context, j Job) error {
	if !j.Blank && j.Erase == config.EraseUnset {
		return errNeedsErase
	}
	// Anything that can fail without the card should fail before erasing it.
	hash, err := system.Output(ctx, p.Runner, system.Cmd{
		Name: "openssl", Args: []string{"passwd", "-6", "-stdin"}, Stdin: strings.NewReader(j.UserPassword + "\n"),
	})
	if err != nil {
		return err
	}
	j.Host.PasswordHash = strings.TrimSpace(string(hash))
	userData, err := bootcfg.UserData(j.Host)
	if err != nil {
		return err
	}
	network, err := bootcfg.NetworkConfig(j.Wifi)
	if err != nil {
		return err
	}

	var written string
	var before []step
	if j.Fetch != nil {
		before = append(before, step{"Downloading image", j.Fetch})
	}
	before = append(before, step{"Checking image", func(ctx context.Context, progress func(int64, int64)) error {
		if j.Fetch != nil && p.DryRun {
			return nil // nothing was downloaded
		}
		if err := checkImage(ctx, j, progress); err != nil || j.Fetch == nil {
			return err
		}
		// Only now, because xz fails on a damaged file with a less helpful error.
		// The steps below read j when they run, so they see the real size.
		size, err := image.Size(ctx, p.Runner, j.Image)
		j.ImageBytes = size
		return err
	}})
	after := append(p.eraseSteps(j),
		step{"Writing image", func(ctx context.Context, progress func(int64, int64)) (err error) {
			written, err = p.write(ctx, j, progress)
			return err
		}},
		step{"Verifying card", func(ctx context.Context, progress func(int64, int64)) error {
			return p.verify(ctx, j, written, progress)
		}},
		step{"Creating partitions", func(ctx context.Context, _ func(int64, int64)) error {
			return p.partition(ctx, j)
		}},
		step{"Configuring", func(ctx context.Context, _ func(int64, int64)) error {
			return p.configure(ctx, j, userData, network)
		}},
	)
	return p.run(ctx, before, after)
}

// Format leaves the card with one empty FAT32 partition.
func (p Pipeline) Format(ctx context.Context, j Job) error {
	if !j.Blank && j.Erase == config.EraseUnset {
		return errNeedsErase
	}
	return p.run(ctx, nil, append(p.eraseSteps(j),
		step{"Creating empty FAT32 card", func(ctx context.Context, _ func(int64, int64)) error {
			if err := p.table(ctx, j.Disk, "label: dos\nstart=2048, type=c\n"); err != nil {
				return err
			}
			return p.sudo(ctx, "mkfs.vfat", "-F", "32", "-n", "SDCARD", device.PartitionPath(j.Disk, 1))
		}}))
}

var errNeedsErase = errors.New("the card already holds data: choose a quick or full erase")

// run does the harmless steps, looks at the device once more, then the rest.
func (p Pipeline) run(ctx context.Context, before, after []step) error {
	total := len(before) + len(after)
	do := func(i int, s step) error {
		p.report(Event{Title: s.title, Step: i + 1, Steps: total})
		return s.run(ctx, func(done, size int64) {
			p.report(Event{Title: s.title, Step: i + 1, Steps: total, Done: done, Total: size})
		})
	}
	for i, s := range before {
		if err := do(i, s); err != nil {
			return err
		}
	}
	if p.Recheck != nil {
		if err := p.Recheck(ctx); err != nil {
			return err
		}
	}
	for i, s := range after {
		if err := do(len(before)+i, s); err != nil {
			return fmt.Errorf("%s: %w\n%w", strings.ToLower(s.title), err, ErrIncomplete)
		}
	}
	return nil
}

func (p Pipeline) report(e Event) {
	if p.Report != nil {
		p.Report(e)
	}
}

func (p Pipeline) sudo(ctx context.Context, name string, args ...string) error {
	return p.Runner.Run(ctx, system.Cmd{Name: name, Args: args, Sudo: true})
}

func checkImage(ctx context.Context, j Job, progress func(int64, int64)) error {
	f, err := os.Open(j.Image)
	if err != nil {
		return err
	}
	defer f.Close()
	if j.SHA256 == "" {
		return nil
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, &meter{ctx: ctx, r: f, total: info.Size(), report: progress}); err != nil {
		return err
	}
	if got := digest(sum); got != j.SHA256 {
		return fmt.Errorf("%w: checksum is %s, expected %s", ErrDamaged, got, j.SHA256)
	}
	return nil
}

func digest(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

func (p Pipeline) eraseSteps(j Job) []step {
	if j.Blank {
		return nil
	}
	return []step{{"Erasing card", func(ctx context.Context, progress func(int64, int64)) error {
		if j.Erase == config.EraseFull {
			return p.writeDisk(ctx, j.Disk, io.LimitReader(zeros{}, j.DiskBytes), j.DiskBytes, progress)
		}
		if len(j.Partitions) > 0 {
			if err := p.sudo(ctx, "wipefs", append([]string{"--all"}, j.Partitions...)...); err != nil {
				return err
			}
		}
		return p.sudo(ctx, "wipefs", "--all", j.Disk)
	}}}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

// writeDisk bypasses the page cache, so progress is what reached the card and
// not what is waiting in memory.
func (p Pipeline) writeDisk(ctx context.Context, disk string, src io.Reader, size int64, progress func(int64, int64)) error {
	m := &meter{ctx: ctx, r: src, total: size, report: progress}
	err := p.Runner.Run(ctx, system.Cmd{
		Name:  "dd",
		Args:  []string{"of=" + disk, "bs=4M", "iflag=fullblock", "oflag=direct", "conv=fsync,nocreat,notrunc", "status=none"},
		Sudo:  true,
		Stdin: m,
	})
	if err == nil && !p.DryRun && m.done != size {
		return fmt.Errorf("wrote %d bytes, expected %d", m.done, size)
	}
	return err
}

func (p Pipeline) openImage(ctx context.Context, j Job) (io.ReadCloser, error) {
	if j.Fetch != nil && p.DryRun {
		// There is no file to open, but the command still belongs in the list.
		return io.NopCloser(strings.NewReader("")), p.Runner.Run(ctx, image.Decompress(j.Image))
	}
	return image.Open(ctx, p.Runner, j.Image)
}

// write returns the checksum of what was sent to the card.
func (p Pipeline) write(ctx context.Context, j Job, progress func(int64, int64)) (string, error) {
	src, err := p.openImage(ctx, j)
	if err != nil {
		return "", err
	}
	defer src.Close()
	if p.DryRun {
		// Wait for the decompressor to be listed before dd is.
		if _, err := io.Copy(io.Discard, src); err != nil {
			return "", err
		}
	}
	sum := sha256.New()
	err = p.writeDisk(ctx, j.Disk, io.TeeReader(src, sum), j.ImageBytes, progress)
	return digest(sum), err
}

func (p Pipeline) verify(ctx context.Context, j Job, want string, progress func(int64, int64)) error {
	sum := sha256.New()
	w := &meter{ctx: ctx, w: sum, total: j.ImageBytes, report: progress}
	err := p.Runner.Run(ctx, system.Cmd{
		Name:   "dd",
		Args:   []string{"if=" + j.Disk, "bs=4M", "iflag=direct,count_bytes", fmt.Sprintf("count=%d", j.ImageBytes), "status=none"},
		Sudo:   true,
		Stdout: w,
	})
	if err != nil || p.DryRun {
		return err
	}
	if digest(sum) != want {
		return errors.New("the data read back differs from what was written; the card or reader may be faulty")
	}
	return nil
}

// table replaces the partition table and waits for the partitions to appear.
func (p Pipeline) table(ctx context.Context, disk, script string) error {
	if err := p.release(ctx, disk); err != nil {
		return err
	}
	err := p.Runner.Run(ctx, system.Cmd{
		Name: "sfdisk", Args: []string{"--quiet", "--wipe", "never", "--wipe-partitions", "never", disk},
		Sudo: true, Stdin: strings.NewReader(script),
	})
	if err != nil {
		return err
	}
	return p.Runner.Run(ctx, system.Cmd{Name: "udevadm", Args: []string{"settle", "--timeout=30"}})
}

// release unmounts whatever a desktop's automounter mounted meanwhile.
func (p Pipeline) release(ctx context.Context, disk string) error {
	mounts, err := device.Mounts(ctx, p.Runner, disk)
	if err != nil {
		return err
	}
	for _, m := range mounts {
		if err := p.sudo(ctx, "umount", "--", m); err != nil {
			return err
		}
	}
	return nil
}

func (p Pipeline) partition(ctx context.Context, j Job) error {
	if err := p.table(ctx, j.Disk, j.Plan.Script(j.DiskID)); err != nil {
		return err
	}
	if !j.Plan.HasHome() {
		return nil
	}
	return p.sudo(ctx, "mkfs.ext4", "-q", "-F", "-L", "home", device.PartitionPath(j.Disk, 3))
}

func (p Pipeline) configure(ctx context.Context, j Job, userData, network []byte) (err error) {
	if err := p.release(ctx, j.Disk); err != nil {
		return err
	}
	m := mounter{p: p, disk: j.Disk}
	// Unmounting must happen even after a cancel.
	defer func() { err = errors.Join(err, m.close(context.WithoutCancel(ctx))) }()

	root, err := m.mount(ctx, 2, "root")
	if err != nil {
		return err
	}
	boot, err := m.mount(ctx, 1, "boot")
	if err != nil {
		return err
	}

	country := ""
	if j.Wifi != nil {
		country = j.Wifi.Country
	}
	if err := p.patch(ctx, filepath.Join(boot, "cmdline.txt"), func(s string) (string, error) {
		return bootcfg.PatchCmdline(s, j.Table.DiskID, j.DiskID, country)
	}); err != nil {
		return err
	}
	if err := p.patch(ctx, filepath.Join(root, "etc/fstab"), func(s string) (string, error) {
		return bootcfg.PatchFstab(s, j.Table.DiskID, j.DiskID, j.Plan.HasHome())
	}); err != nil {
		return err
	}
	if j.USBSSH {
		if err := p.enableUSB(ctx, root, boot, j.DiskID); err != nil {
			return err
		}
	}
	if err := p.put(ctx, filepath.Join(boot, "user-data"), userData); err != nil {
		return err
	}
	if err := p.put(ctx, filepath.Join(boot, "network-config"), network); err != nil {
		return err
	}
	if !j.Plan.HasHome() {
		return nil
	}

	home, err := m.mount(ctx, 3, "home")
	if err != nil {
		return err
	}
	// The image's first user already has files; cloud-init renames that user.
	if err := p.sudo(ctx, "cp", "--archive", root+"/home/.", home+"/"); err != nil {
		return err
	}
	return p.create(ctx, root, bootcfg.File{Path: bootcfg.HomeDropInPath, Mode: "644", Content: bootcfg.HomeDropIn})
}

func (p Pipeline) enableUSB(ctx context.Context, root, boot string, diskID uint32) error {
	if err := p.patch(ctx, filepath.Join(boot, "config.txt"), func(s string) (string, error) {
		return bootcfg.PatchConfigTxt(s), nil
	}); err != nil {
		return err
	}
	for _, f := range bootcfg.USBFiles(diskID) {
		if err := p.create(ctx, root, f); err != nil {
			return err
		}
	}
	return nil
}

// create writes a new file to the root partition.
func (p Pipeline) create(ctx context.Context, root string, f bootcfg.File) error {
	path := filepath.Join(root, f.Path)
	if err := p.sudo(ctx, "mkdir", "--parents", filepath.Dir(path)); err != nil {
		return err
	}
	if err := p.put(ctx, path, []byte(f.Content)); err != nil {
		return err
	}
	return p.sudo(ctx, "chmod", f.Mode, path)
}

func (p Pipeline) patch(ctx context.Context, path string, change func(string) (string, error)) error {
	raw, err := system.Output(ctx, p.Runner, system.Cmd{Name: "cat", Args: []string{"--", path}, Sudo: true})
	if err != nil {
		return err
	}
	text, err := change(string(raw))
	if err != nil {
		return err
	}
	return p.put(ctx, path, []byte(text))
}

func (p Pipeline) put(ctx context.Context, path string, data []byte) error {
	return p.Runner.Run(ctx, system.Cmd{Name: "tee", Args: []string{"--", path}, Sudo: true, Stdin: bytes.NewReader(data)})
}

type mounter struct {
	p       Pipeline
	disk    string
	dir     string
	points  []string // created
	mounted []string
}

func (m *mounter) mount(ctx context.Context, partition int, name string) (string, error) {
	if m.dir == "" {
		dir, err := os.MkdirTemp("", "berryprep-")
		if err != nil {
			return "", err
		}
		m.dir = dir
	}
	point := filepath.Join(m.dir, name)
	if err := os.Mkdir(point, 0o700); err != nil {
		return "", err
	}
	m.points = append(m.points, point)
	if err := m.p.sudo(ctx, "mount", device.PartitionPath(m.disk, partition), point); err != nil {
		return "", err
	}
	m.mounted = append(m.mounted, point)
	return point, nil
}

func (m *mounter) close(ctx context.Context) error {
	var errs []error
	for _, point := range slices.Backward(m.mounted) {
		errs = append(errs, m.p.sudo(ctx, "umount", "--", point))
	}
	// Remove, never RemoveAll: if an unmount failed this is still the card.
	for _, point := range m.points {
		os.Remove(point)
	}
	if m.dir != "" {
		os.Remove(m.dir)
	}
	return errors.Join(append(errs, m.p.Runner.Run(ctx, system.Cmd{Name: "sync"}))...)
}

// meter counts bytes on their way through and reports at most ten times a second.
type meter struct {
	ctx         context.Context
	r           io.Reader
	w           io.Writer
	done, total int64
	report      func(done, total int64)
	last        time.Time
}

func (m *meter) Read(b []byte) (int, error) {
	if err := m.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := m.r.Read(b)
	m.add(n)
	return n, err
}

func (m *meter) Write(b []byte) (int, error) {
	n, err := m.w.Write(b)
	m.add(n)
	return n, err
}

func (m *meter) add(n int) {
	m.done += int64(n)
	if now := time.Now(); m.done == m.total || now.Sub(m.last) >= 100*time.Millisecond {
		m.last = now
		m.report(min(m.done, m.total), m.total)
	}
}
