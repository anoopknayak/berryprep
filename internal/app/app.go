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
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/berryprep/internal/bootcfg"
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
}

type options struct {
	config, image, sha256, confirm   string
	skipChecksum, dryRun, formatOnly bool
}

// ErrCancelled means the user left before anything was changed.
var ErrCancelled = errors.New("cancelled, nothing was changed")

func (a App) Run(ctx context.Context, args []string) error {
	var o options
	flags := flag.NewFlagSet("berryprep", flag.ContinueOnError)
	flags.SetOutput(a.Out)
	flags.StringVar(&o.config, "config", "", "read the answers from a TOML `file` instead of asking")
	flags.StringVar(&o.image, "image", "", "Raspberry Pi OS image `file` (.img.xz or .img)")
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
	table  layout.Table
	bytes  int64
	sha256 string
}

func (a App) decide(ctx context.Context, o options, disks []device.Disk) (decision, error) {
	s := config.Settings{Hostname: "raspberrypi", User: a.User, Timezone: a.Timezone, AddHost: true}
	if o.config != "" {
		var err error
		if s, err = config.Load(o.config, s); err != nil {
			return decision{}, err
		}
	}
	if o.image != "" {
		s.Image = o.image
	}
	if o.sha256 != "" {
		s.SHA256 = o.sha256
	}

	seen := map[string]inspected{}
	inspect := func(path string) (layout.Table, error) {
		if _, ok := seen[path]; !ok {
			found, err := a.inspect(ctx, path, s.SHA256, o.skipChecksum)
			if err != nil {
				return layout.Table{}, err
			}
			seen[path] = found
		}
		return seen[path].table, nil
	}
	env := ui.Env{Inspect: inspect, KeyExists: sshkey.Exists, Home: a.Home, FormatOnly: o.formatOnly}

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
		if env.Images = a.findImages(); s.Image != "" {
			env.Images = []string{s.Image}
		}
		switch len(env.Images) {
		case 0:
			return decision{}, errors.New("no image found here or in ~/Downloads: use --image, or get one from https://www.raspberrypi.com/software/operating-systems/")
		case 1:
			if _, err := inspect(env.Images[0]); err != nil {
				return decision{}, err
			}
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
		if table, err = env.Inspect(s.Image); err != nil {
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
	return inspected{table, size, strings.ToLower(sum)}, nil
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

	if o.dryRun {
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
		return err
	}
	if o.formatOnly {
		fmt.Fprintf(a.Out, "Done. %s is empty and ready for use.\n", d.disk.Path)
		return nil
	}
	return a.finish(d.s, key)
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
