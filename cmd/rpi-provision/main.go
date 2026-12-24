// Command rpi-provision writes Raspberry Pi OS to an SD card and sets up
// partitions, Wi-Fi and key-based SSH for the first boot.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/anoopknayak/rpi-provision/internal/app"
	"github.com/anoopknayak/rpi-provision/internal/config"
	"github.com/anoopknayak/rpi-provision/internal/device"
	"github.com/anoopknayak/rpi-provision/internal/image"
	"github.com/anoopknayak/rpi-provision/internal/pipeline"
	"github.com/anoopknayak/rpi-provision/internal/system"
)

var version = "dev" // set by the release build

func main() {
	if len(os.Args) == 2 && strings.TrimLeft(os.Args[1], "-") == "version" {
		fmt.Println("rpi-provision", version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	fmt.Fprintln(os.Stderr, "rpi-provision:", err)
	stop()
	os.Exit(1)
}

func run(ctx context.Context) error {
	if missing := system.Missing(pipeline.Tools...); len(missing) > 0 {
		return fmt.Errorf("missing tools: %s\nOn Debian or Ubuntu: sudo apt install dosfstools e2fsprogs fdisk openssl util-linux xz-utils",
			strings.Join(missing, ", "))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	runner := system.Exec{}
	return app.App{
		Runner: runner, In: os.Stdin, Out: os.Stdout,
		Terminal: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		Getenv:   os.Getenv, ReadPassword: readPassword,
		Home: home, Dir: dir, User: userName(), Timezone: timezone(),
		Disks: func(ctx context.Context) ([]device.Disk, error) { return device.Discover(ctx, runner) },
		Get:   image.Download,
	}.Run(ctx, os.Args[1:])
}

func readPassword(prompt string) (string, error) {
	fmt.Print(prompt)
	raw, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	return string(raw), err
}

func userName() string {
	if name := os.Getenv("USER"); config.CheckUser(name) == nil {
		return name
	}
	return "pi"
}

// timezone suggests this computer's own.
func timezone() string {
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(target, "/zoneinfo/"); ok && config.CheckTimezone(name) == nil {
			return name
		}
	}
	return "Etc/UTC"
}
