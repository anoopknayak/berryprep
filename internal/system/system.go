// Package system runs external commands. Nothing else in the program does.
package system

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

type Cmd struct {
	Name   string
	Args   []string
	Sudo   bool
	Stdin  io.Reader
	Stdout io.Writer
}

type Runner interface {
	Run(context.Context, Cmd) error
}

// Output runs cmd and returns what it printed.
func Output(ctx context.Context, r Runner, cmd Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	err := r.Run(ctx, cmd)
	return out.Bytes(), err
}

func (c Cmd) argv() []string {
	argv := append([]string{c.Name}, c.Args...)
	if c.Sudo {
		// -n: a password prompt would corrupt the TUI. Sign-in happens earlier.
		argv = append([]string{"sudo", "-n", "--"}, argv...)
	}
	return argv
}

// String renders the command so it can be pasted into a shell.
func (c Cmd) String() string {
	words := append([]string{c.Name}, c.Args...)
	if c.Sudo {
		words = append([]string{"sudo"}, words...)
	}
	for i, w := range words {
		if w == "" || strings.ContainsAny(w, " \t\n\"'`$&|;<>()*?[]#~\\!{}") {
			words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

// Exec runs commands for real.
type Exec struct{}

func (Exec) Run(ctx context.Context, c Cmd) error {
	if c.Name == "dd" {
		// Ubuntu's default dd is the Rust one. With iflag=direct, version 0.8
		// fails on some devices, so use the GNU one that is installed next to it:
		// https://github.com/uutils/coreutils/issues/12085
		if _, err := exec.LookPath("gnudd"); err == nil {
			c.Name = "gnudd"
		}
	}
	if c.Sudo {
		return runPiped(ctx, c)
	}
	argv := c.argv()
	return run(ctx, exec.CommandContext(ctx, argv[0], argv[1:]...), c)
}

// runPiped leaves the process unsignalled on cancel: root's children refuse
// signals from us, but they stop once their pipes close.
func runPiped(ctx context.Context, c Cmd) error {
	argv := c.argv()
	return run(ctx, exec.Command(argv[0], argv[1:]...), c)
}

func run(ctx context.Context, cmd *exec.Cmd, c Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stdin := c.Stdin
	if stdin == nil {
		// An empty pipe rather than the terminal, so sudo never competes with
		// the TUI for keystrokes.
		stdin = strings.NewReader("")
	}
	cmd.Stdin = cancelReader{ctx, stdin}
	if c.Stdout != nil {
		cmd.Stdout = cancelWriter{ctx, c.Stdout}
	}
	var stderr tail
	cmd.Stderr = &stderr
	cmd.Env = append(os.Environ(), "LC_ALL=C")

	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return fmt.Errorf("%s: %w: %s", c.Name, err, msg)
		}
		return fmt.Errorf("%s: %w", c.Name, err)
	}
	return nil
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (c cancelReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type cancelWriter struct {
	ctx context.Context
	w   io.Writer
}

func (c cancelWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// tail keeps the last part of a command's error output.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	const limit = 2048
	*t = append(*t, p...)
	if extra := len(*t) - limit; extra > 0 {
		*t = append((*t)[:0], (*t)[extra:]...)
	}
	return len(p), nil
}

// Missing returns the tools that are not installed. The sbin directories are
// searched too, because sudo finds them even when the user's PATH does not.
func Missing(tools ...string) []string {
	var missing []string
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err == nil {
			continue
		}
		if !inSbin(tool) {
			missing = append(missing, tool)
		}
	}
	return missing
}

func inSbin(tool string) bool {
	for _, dir := range []string{"/usr/sbin/", "/sbin/"} {
		if _, err := exec.LookPath(dir + tool); err == nil {
			return true
		}
	}
	return false
}
