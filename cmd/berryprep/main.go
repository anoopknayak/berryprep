// Command berryprep writes Raspberry Pi OS to an SD card and sets up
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

	"github.com/anoopknayak/berryprep/internal/app"
	"github.com/anoopknayak/berryprep/internal/catalog"
	"github.com/anoopknayak/berryprep/internal/config"
	"github.com/anoopknayak/berryprep/internal/device"
	"github.com/anoopknayak/berryprep/internal/image"
	"github.com/anoopknayak/berryprep/internal/pipeline"
	"github.com/anoopknayak/berryprep/internal/system"
)

var version = "dev" // set by the release build

func main() {
	if len(os.Args) == 2 && strings.TrimLeft(os.Args[1], "-") == "version" {
		fmt.Println("berryprep", version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return
	}
	fmt.Fprintln(os.Stderr, "berryprep:", err)
	stop()
	os.Exit(1)
}

func run(ctx context.Context) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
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
		Catalog: catalog.Catalog{
			Base: "https://downloads.raspberrypi.com", Dir: filepath.Join(cache, "berryprep"), Runner: runner,
		},
		Missing: system.Missing(pipeline.Tools...),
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
