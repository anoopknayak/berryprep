// Package app connects flags, questions, checks and the pipeline.
package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/image"
	"github.com/anoopknayak/berryprep/internal/layout"
	"github.com/anoopknayak/berryprep/internal/pi"
	"github.com/anoopknayak/berryprep/internal/pipeline"
	"github.com/anoopknayak/berryprep/internal/sshkey"
	"github.com/anoopknayak/berryprep/internal/system"
	"github.com/anoopknayak/berryprep/internal/ui"
)

// App is the program with everything it needs from its surroundings.
type App struct {
	Runner       system.Runner
	In           io.Reader
	Out          io.Writer
	Terminal     bool // questions and the TUI are possible
	Plain        bool // progress as lines
	Getenv       func(string) string
	ReadPassword func(prompt string) (string, error)
	Home, Dir    string
	User         string // suggested user name
	Timezone     string
	Disks        func(context.Context) ([]device.Disk, error)
	Get          image.Getter
	Catalog      catalog.Catalog
	Missing      []string // tools that are not installed
}

type options struct {
	config, image, sha256, confirm   string
	os, osVersion                    string
	skipChecksum, dryRun, formatOnly bool
	listOS, clearCache               bool
}

// ErrCancelled means the user left before anything was changed.
var ErrCancelled = errors.New("cancelled, nothing was changed")

func (a App) Run(ctx context.Context, args []string) error {
	var o options
	flags := flag.NewFlagSet("berryprep", flag.ContinueOnError)
	flags.SetOutput(a.Out)
	flags.StringVar(&o.config, "config", "", "read the answers from a TOML `file` instead of asking")
	flags.StringVar(&o.image, "image", "", "Raspberry Pi OS image `file` (.img.xz or .img)")
	flags.StringVar(&o.os, "os", "", "download this Raspberry Pi OS `edition`: "+catalog.IDs())
	flags.StringVar(&o.osVersion, "os-version", "", "with --os: release `date` such as 2026-12-24 (default latest)")
	flags.BoolVar(&o.listOS, "list-os", false, "list the editions and versions that can be downloaded")
	flags.BoolVar(&o.clearCache, "clear-cache", false, "remove all downloaded images")
	flags.StringVar(&o.sha256, "sha256", "", "expected SHA-256 `checksum` of the image file")
	flags.BoolVar(&o.skipChecksum, "skip-checksum", false, "use an image without a known checksum")
	flags.StringVar(&o.confirm, "confirm", "", "with --config: erase this `device` (such as sde) without asking")
	flags.BoolVar(&o.dryRun, "dry-run", false, "print the commands without running them")
	flags.BoolVar(&o.formatOnly, "format-only", false, "leave an empty FAT32 card instead of installing")
	flags.BoolVar(&a.Plain, "plain", a.Plain, "show progress as plain lines")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if a.Getenv("SUDO_USER") != "" {
		return errors.New("run this without sudo: it asks for sudo itself, and your SSH key must belong to you")
	}
	switch {
	case o.clearCache && o.dryRun:
		return errors.New("--clear-cache cannot be combined with --dry-run")
	case o.clearCache:
		return a.clearCache()
	case o.listOS:
		return a.listOS(ctx)
	case len(a.Missing) > 0:
		return fmt.Errorf("missing tools: %s\nOn Debian or Ubuntu: sudo apt install dosfstools e2fsprogs fdisk openssl util-linux xz-utils",
			strings.Join(a.Missing, ", "))
	}

	disks, err := a.Disks(ctx)
	if err != nil {
		return err
	}
	plan, err := a.decide(ctx, o, disks)
	if err != nil {
		return err
	}
	return a.carryOut(ctx, o, plan)
}

// decision is a complete, confirmed set of answers.
type decision struct {
	disk  device.Disk
	s     config.Settings
	image inspected
}

type inspected struct {
	table    layout.Table
	bytes    int64
	sha256   string
	official bool           // chosen by edition and version, kept in the cache
	download *catalog.Image // nil: the file is already there
}

func (a App) decide(ctx context.Context, o options, disks []device.Disk) (decision, error) {
	s := config.Settings{Hostname: "raspberrypi", User: a.User, Timezone: a.Timezone, AddHost: true}
	if o.config != "" {
		var err error
		if s, err = config.Load(o.config, s); err != nil {
			return decision{}, err
		}
	}
	if err := o.chooseImage(&s); err != nil {
		return decision{}, err
	}

	seen := map[string]inspected{}
	inspect := func(path string) (layout.Table, error) {
		if _, ok := seen[path]; !ok {
			found, err := a.inspect(ctx, path, s.SHA256, o.skipChecksum)
			if err != nil {
				return layout.Table{}, err
			}
			// With a checksum from the user, a mismatch may not be the file's fault.
			found.official = s.SHA256 == "" && slices.Contains(a.Catalog.CachedImages(), path)
			seen[path] = found
		}
		return seen[path].table, nil
	}
	paths := map[string]string{} // by edition and version
	resolve := func(edition, version string) (string, layout.Table, error) {
		key := edition + " " + version
		if _, ok := paths[key]; !ok {
			path, found, err := a.resolve(ctx, edition, version)
			if err != nil {
				return "", layout.Table{}, err
			}
			paths[key], seen[path] = path, found
		}
		return paths[key], seen[paths[key]].table, nil
	}
	env := ui.Env{
		Inspect: inspect, Resolve: resolve, KeyExists: sshkey.Exists, Home: a.Home, FormatOnly: o.formatOnly,
		Cached: func(edition, version string) bool {
			e, _ := catalog.Find(edition)
			return a.Catalog.Cached(e, version) != ""
		},
		Download: func(path string) string {
			if d := seen[path].download; d != nil {
				return fmt.Sprintf("%s, kept in %s", layout.FormatSize(d.Bytes), a.Catalog.Dir)
			}
			return ""
		},
	}

	if o.config != "" {
		disk, s, err := a.fromConfig(o, env, disks, s)
		return decision{disk, s, seen[s.Image]}, err
	}

	if !a.Terminal {
		return decision{}, errors.New("no terminal to ask questions on: use --config")
	}
	if env.Disks = device.Candidates(disks); len(env.Disks) == 0 {
		return decision{}, a.noCard(disks)
	}
	if !o.formatOnly {
		if err := a.offerImages(ctx, &env, &s); err != nil {
			return decision{}, err
		}
	}
	s.ReadSecrets(a.Getenv)
	w := ui.NewWizard(env, s)
	if _, err := tea.NewProgram(w, tea.WithContext(ctx)).Run(); err != nil {
		return decision{}, err
	}
	if !w.Confirmed() {
		return decision{}, ErrCancelled
	}
	s = w.Settings()
	return decision{w.Disk(), s, seen[s.Image]}, nil
}

// chooseImage lets the flags replace whatever the config file says.
func (o options) chooseImage(s *config.Settings) error {
	if o.image != "" && o.os != "" {
		return errors.New("--image and --os cannot be combined: choose one")
	}
	if o.image != "" {
		s.Image, s.OS, s.OSVersion = o.image, "", ""
	}
	if o.os != "" {
		s.OS, s.OSVersion, s.Image, s.SHA256 = o.os, catalog.Latest, "", ""
	}
	if o.osVersion != "" {
		if s.OS == "" {
			return errors.New("--os-version needs --os")
		}
		s.OSVersion = o.osVersion
	}
	if o.sha256 != "" {
		if s.OS != "" {
			return errors.New("--sha256 is only for --image: downloads are always checked against the published checksum")
		}
		s.SHA256 = o.sha256
	}
	return s.CheckOS()
}

// offerImages fills in what the wizard can choose from. An image that was
// already chosen is the only one offered.
func (a App) offerImages(ctx context.Context, env *ui.Env, s *config.Settings) error {
	switch {
	case s.OS != "":
		path, _, err := env.Resolve(s.OS, s.OSVersion)
		if err != nil {
			return err
		}
		env.Images = []string{path}
		return nil
	case s.Image != "":
		env.Images = []string{s.Image}
	default:
		fmt.Fprintln(a.Out, "Looking up Raspberry Pi OS versions…")
		var err error
		env.Listings, err = a.Catalog.Discover(ctx)
		if err != nil {
			env.ListingNote = "Some versions could not be looked up. Check your internet connection to see all of them."
		}
		env.Images = append(a.findImages(), a.unlisted(env.Listings)...)
		if len(env.Listings) == 0 && len(env.Images) == 0 {
			return fmt.Errorf("cannot look up Raspberry Pi OS versions: %w\nNo image was found here or in ~/Downloads either: use --image", err)
		}
	}
	if len(env.Listings) == 0 && len(env.Images) == 1 {
		_, err := env.Inspect(env.Images[0])
		return err
	}
	return nil
}

// unlisted returns the finished downloads that the listings do not cover, as
// when there is no connection.
func (a App) unlisted(listings []catalog.Listing) []string {
	images := a.Catalog.CachedImages()
	for _, l := range listings {
		for _, version := range l.Versions {
			if path := a.Catalog.Cached(l.Edition, version); path != "" {
				images = slices.DeleteFunc(images, func(image string) bool { return image == path })
			}
		}
	}
	return images
}

// resolve finds the image for an edition, preferring a finished download.
func (a App) resolve(ctx context.Context, id, version string) (string, inspected, error) {
	edition, _ := catalog.Find(id) // checked with the other settings
	if version == catalog.Latest {
		versions, err := a.Catalog.Versions(ctx, edition)
		if err != nil {
			return "", inspected{}, fmt.Errorf("cannot look up the latest version: %w", err)
		}
		version = versions[0]
	}
	var damaged error
	if path := a.Catalog.Cached(edition, version); path != "" {
		found, err := a.inspect(ctx, path, "", false)
		if err == nil || ctx.Err() != nil {
			found.official = true
			return path, found, err
		}
		damaged = fmt.Errorf("the kept download was damaged and has been removed: %w", err)
		if err := a.Catalog.Remove(path); err != nil {
			return "", inspected{}, errors.Join(damaged, err)
		}
	}
	img, err := a.Catalog.Resolve(ctx, edition, version)
	if err != nil {
		return "", inspected{}, errors.Join(damaged, err)
	}
	return img.Path, inspected{
		table: img.Table, sha256: img.SHA256, official: true, download: &img,
		bytes: img.Table.Root.End() * layout.SectorSize, // nothing follows root in these images
	}, nil
}

func (a App) fromConfig(o options, env ui.Env, disks []device.Disk, s config.Settings) (device.Disk, config.Settings, error) {
	disk, err := device.Find(disks, s.Device)
	if err != nil {
		var names []string
		for _, d := range device.Candidates(disks) {
			names = append(names, strings.TrimSpace(d.Path+" "+d.ID))
		}
		if len(names) == 0 {
			return disk, s, a.noCard(disks)
		}
		return disk, s, fmt.Errorf("%w; available: %s", err, strings.Join(names, ", "))
	}
	if why := disk.Refusal(); why != "" {
		return disk, s, fmt.Errorf("%s: %s", disk.Path, why)
	}
	if !disk.Blank() && s.Erase == config.EraseUnset {
		return disk, s, fmt.Errorf(`%s already holds data: set erase = "quick" or "full" in the config`, disk.Path)
	}

	var table layout.Table
	if !o.formatOnly {
		s.ReadSecrets(a.Getenv)
		if err := a.askSecrets(&s); err != nil {
			return disk, s, err
		}
		if err := s.Validate(); err != nil {
			return disk, s, err
		}
		if _, err := sshkey.Exists(s.KeyFile(a.Home)); err != nil {
			return disk, s, err
		}
		if s.OS != "" {
			s.Image, table, err = env.Resolve(s.OS, s.OSVersion)
		} else {
			table, err = env.Inspect(s.Image)
		}
		if err != nil {
			return disk, s, err
		}
		if s.Layout == nil {
			choice := layout.Default(table, disk.Size)
			s.Layout = &choice
		}
		if _, err := layout.New(table, disk.Size, *s.Layout); err != nil {
			return disk, s, err
		}
	}

	fmt.Fprintln(a.Out, ui.Summary(env, disk, table, s))
	fmt.Fprintln(a.Out)
	return disk, s, a.confirm(o, disk)
}

func (a App) confirm(o options, disk device.Disk) error {
	typed := o.confirm
	switch {
	case o.dryRun:
		return nil
	case typed != "":
	case !a.Terminal:
		return fmt.Errorf("nobody to ask: add --confirm %s to erase %s", disk.Name, disk.Path)
	default:
		fmt.Fprintf(a.Out, "Type %s to erase this card and start: ", disk.Name)
		line, err := bufio.NewReader(a.In).ReadString('\n')
		if err != nil && line == "" {
			return ErrCancelled
		}
		typed = strings.TrimSpace(line)
	}
	if typed != disk.Name {
		return fmt.Errorf("%q does not match %s, nothing was changed", typed, disk.Name)
	}
	return nil
}

func (a App) askSecrets(s *config.Settings) error {
	ask := func(dst *string, prompt, variable string) error {
		if *dst != "" {
			return nil
		}
		if !a.Terminal {
			return fmt.Errorf("%s is missing: set %s", strings.ToLower(prompt), variable)
		}
		v, err := a.ReadPassword(prompt + ": ")
		*dst = v
		return err
	}
	if err := ask(&s.UserPassword, "Password for "+s.User, "RPI_USER_PASSWORD"); err != nil {
		return err
	}
	if s.Wifi == nil || s.WifiOpen {
		return nil
	}
	return ask(&s.Wifi.Password, "Wi-Fi password for "+s.Wifi.SSID, "RPI_WIFI_PASSWORD")
}

func (a App) inspect(ctx context.Context, path, sum string, skipChecksum bool) (inspected, error) {
	table, err := image.Table(ctx, a.Runner, path)
	if err != nil {
		return inspected{}, err
	}
	size, err := image.Size(ctx, a.Runner, path)
	if err != nil {
		return inspected{}, err
	}
	if sum == "" && !skipChecksum {
		if sum, err = image.Checksum(ctx, a.Get, path); err != nil {
			return inspected{}, fmt.Errorf("cannot check %s: %w; use --sha256, or --skip-checksum to go without", filepath.Base(path), err)
		}
	}
	return inspected{table: table, bytes: size, sha256: strings.ToLower(sum)}, nil
}

func (a App) noCard(disks []device.Disk) error {
	lines := []string{"no usable card found"}
	for _, d := range disks {
		lines = append(lines, fmt.Sprintf("  %s: %s", d.Path, d.Refusal()))
	}
	if a.Getenv("WSL_DISTRO_NAME") != "" {
		lines = append(lines, "On WSL, pass the reader on from Windows first, in PowerShell as administrator:",
			"  usbipd list",
			"  usbipd bind --busid <id>",
			"  usbipd attach --wsl --busid <id>")
	}
	return errors.New(strings.Join(lines, "\n"))
}

func (a App) findImages() []string {
	var found []string
	for _, dir := range []string{a.Dir, filepath.Join(a.Home, "Downloads")} {
		for _, pattern := range []string{"*.img.xz", "*.img"} {
			matches, _ := filepath.Glob(filepath.Join(dir, pattern)) // the patterns are valid
			for _, m := range matches {
				if !slices.Contains(found, m) {
					found = append(found, m)
				}
			}
		}
	}
	return found
}

func (a App) carryOut(ctx context.Context, o options, d decision) error {
	job := pipeline.Job{
		Disk: d.disk.Path, DiskBytes: d.disk.Size, Blank: d.disk.Blank(), Erase: d.s.Erase,
		Image: d.s.Image, SHA256: d.image.sha256, ImageBytes: d.image.bytes, Table: d.image.table,
		UserPassword: d.s.UserPassword, Wifi: d.s.Wifi, USBSSH: d.s.USBSSH,
		Host: bootcfg.Host{
			Hostname: d.s.Hostname, Timezone: d.s.Timezone, User: d.s.User,
			PasswordlessSudo: d.s.PasswordlessSudo, AuthorizedKey: "(public key)",
		},
	}
	for _, p := range d.disk.Partitions {
		job.Partitions = append(job.Partitions, p.Path)
	}
	p := pipeline.Pipeline{Runner: a.Runner}
	if !o.formatOnly {
		var err error
		if job.Plan, err = layout.New(d.image.table, d.disk.Size, *d.s.Layout); err != nil {
			return err
		}
		job.DiskID = newDiskID(d.image.table.DiskID)
	}
	if img := d.image.download; img != nil {
		job.Fetch = func(ctx context.Context, progress func(int64, int64)) error {
			return a.Catalog.Download(ctx, *img, progress)
		}
	}

	if o.dryRun {
		if img := d.image.download; img != nil {
			job.Fetch = func(context.Context, func(int64, int64)) error {
				_, err := fmt.Fprintf(a.Out, "# download %s to %s\n", img.URL, img.Path)
				return err
			}
		}
		p.Runner, p.DryRun = pipeline.DryRunner{Out: a.Out, Table: d.image.table}, true
		if o.formatOnly {
			return p.Format(ctx, job)
		}
		return p.Provision(ctx, job)
	}

	if err := a.Runner.Run(ctx, system.Cmd{Name: "sudo", Args: []string{"-v"}}); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.keepSudo(ctx)

	p.Recheck = func(ctx context.Context) error {
		disks, err := a.Disks(ctx)
		if err != nil {
			return err
		}
		now, err := device.Find(disks, d.disk.Path)
		if err != nil {
			return err
		}
		return device.Same(d.disk, now)
	}
	key := d.s.KeyFile(a.Home)
	if !o.formatOnly {
		line, _, err := sshkey.Ensure(key, d.s.User+"@"+d.s.Hostname, d.s.KeyPassphrase)
		if err != nil {
			return err
		}
		job.Host.AuthorizedKey = line
	}
	err := a.showProgress(ctx, cancel, func(report func(pipeline.Event)) error {
		p.Report = report
		if o.formatOnly {
			return p.Format(ctx, job)
		}
		return p.Provision(ctx, job)
	})
	if err != nil {
		return a.explain(err, d)
	}
	if o.formatOnly {
		fmt.Fprintf(a.Out, "Done. %s is empty and ready for use.\n", d.disk.Path)
		return nil
	}
	if err := a.finish(d.s, key); err != nil {
		return err
	}
	if d.image.official {
		a.explainCache()
	}
	return nil
}

// explain removes a damaged download, which would otherwise be used again.
func (a App) explain(err error, d decision) error {
	if !d.image.official || !errors.Is(err, pipeline.ErrDamaged) {
		return err
	}
	return errors.Join(err, a.Catalog.Remove(d.s.Image), errors.New("the damaged download was removed: run this again to get a new copy"))
}

func (a App) explainCache() {
	var total int64
	for _, path := range a.Catalog.CachedImages() {
		if info, err := os.Stat(path); err == nil {
			total += info.Size()
		}
	}
	fmt.Fprintf(a.Out, "\nDownloaded images are kept in %s (%s) for the next card.\nTo remove them: berryprep --clear-cache\n",
		a.Catalog.Dir, layout.FormatSize(total))
}

func (a App) clearCache() error {
	files, bytes, err := a.Catalog.Clear()
	if err != nil {
		return err
	}
	if files == 0 {
		fmt.Fprintf(a.Out, "There are no downloads in %s.\n", a.Catalog.Dir)
		return nil
	}
	fmt.Fprintf(a.Out, "Removed %d downloaded image(s) from %s, %s in total.\n", files, a.Catalog.Dir, layout.FormatSize(bytes))
	return nil
}

func (a App) listOS(ctx context.Context) error {
	listings, err := a.Catalog.Discover(ctx)
	for _, l := range listings {
		fmt.Fprintf(a.Out, "%s: %s\n", l.ID, l.Name)
		for row := range slices.Chunk(l.Versions, 6) {
			fmt.Fprintf(a.Out, "  %s\n", strings.Join(row, "  "))
		}
	}
	return err
}

// keepSudo stops the sign-in from expiring during a long write.
func (a App) keepSudo(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = a.Runner.Run(ctx, system.Cmd{Name: "sudo", Args: []string{"-n", "-v"}}) // the next step reports a failure
		}
	}
}

func (a App) showProgress(ctx context.Context, cancel func(), work func(func(pipeline.Event)) error) error {
	if !a.Terminal || a.Plain {
		return work(ui.Plain(a.Out))
	}
	program := tea.NewProgram(ui.NewProgress(cancel), tea.WithoutSignalHandler())
	result := make(chan error, 1)
	go func() {
		err := work(func(e pipeline.Event) { program.Send(e) })
		result <- err
		program.Send(ui.Finished{Err: err})
	}()
	if _, err := program.Run(); err != nil {
		cancel()
		program.Kill()
		return errors.Join(err, <-result)
	}
	return <-result
}

func (a App) finish(s config.Settings, key string) error {
	fmt.Fprintf(a.Out, "Done. Move the card to the Pi and switch it on. Once it has started:\n\n")
	command := fmt.Sprintf("ssh -i %s %s@%s.local", key, s.User, s.Hostname)
	if s.AddHost {
		added, err := sshkey.AddHost(filepath.Join(a.Home, ".ssh", "config"), s.Hostname, s.User, key)
		switch {
		case err != nil:
			fmt.Fprintf(a.Out, "(~/.ssh/config was not changed: %v)\n", err)
		case added:
			command = "ssh " + s.Hostname
		default:
			fmt.Fprintf(a.Out, "(~/.ssh/config already has an entry for %s, which was left alone)\n", s.Hostname)
		}
	}
	fmt.Fprintf(a.Out, "  %s\n\n", command)
	if s.USBSSH {
		a.explainUSB(s, key)
	}
	fmt.Fprintf(a.Out, "If %s.local is not found, use the Pi's IP address from your router.\n", s.Hostname)
	fmt.Fprintf(a.Out, "If ssh warns that the host key changed: ssh-keygen -R %s.local\n", s.Hostname)
	return nil
}

func (a App) explainUSB(s config.Settings, key string) {
	command := fmt.Sprintf("ssh -i %s %s@%s", key, s.User, bootcfg.USBAddress)
	if s.AddHost {
		_, err := sshkey.AddUSBHost(filepath.Join(a.Home, ".ssh", "config"), s.Hostname, bootcfg.USBAddress, s.User, key)
		if err == nil {
			command = "ssh " + s.Hostname + "-usb"
		}
	}
	model, _ := pi.Find(s.Model) // checked with the other settings
	fmt.Fprintf(a.Out, "Or over USB, without Wi-Fi: connect a data cable to %s.\n\n  %s\n\n", model.USBPort, command)
	fmt.Fprintf(a.Out, "Windows needs Raspberry Pi's driver for this, also when you use WSL:\n")
	fmt.Fprintf(a.Out, "https://github.com/raspberrypi/rpi-usb-gadget/releases\n\n")
}

func newDiskID(not uint32) uint32 {
	for {
		var b [4]byte
		rand.Read(b[:]) // never fails
		if id := binary.LittleEndian.Uint32(b[:]); id != 0 && id != not {
			return id
		}
	}
}
