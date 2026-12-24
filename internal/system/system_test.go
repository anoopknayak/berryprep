package system

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRunStreamsBothWays(t *testing.T) {
	var out bytes.Buffer
	err := Exec{}.Run(t.Context(), Cmd{Name: "tr", Args: []string{"a-z", "A-Z"}, Stdin: strings.NewReader("card"), Stdout: &out})
	if err != nil || out.String() != "CARD" {
		t.Fatalf("got %q, %v", out.String(), err)
	}
}

func TestFailureShowsTheToolsOwnMessage(t *testing.T) {
	err := Exec{}.Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo 'device is busy' >&2; exit 3"}})
	if err == nil || !strings.Contains(err.Error(), "device is busy") || !strings.Contains(err.Error(), "sh") {
		t.Fatalf("err = %v", err)
	}
}

// Sudo children belong to root and cannot be signalled, so cancelling has to
// work by closing their pipes.
func TestCancelStopsAStreamWithoutSignals(t *testing.T) {
	tests := map[string]Cmd{
		"writing to a command":   {Name: "cat", Stdin: endless{}},
		"reading from a command": {Name: "yes", Stdout: &bytes.Buffer{}},
	}
	for name, cmd := range tests {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- runPiped(ctx, cmd) }()
			time.Sleep(20 * time.Millisecond)
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want context.Canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command still running after cancel")
			}
		})
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestSudoNeverPrompts(t *testing.T) {
	got := Cmd{Name: "wipefs", Args: []string{"-a", "/dev/sde"}, Sudo: true}.argv()
	if want := []string{"sudo", "-n", "--", "wipefs", "-a", "/dev/sde"}; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestCmdStringIsPasteable(t *testing.T) {
	got := Cmd{Name: "mkfs.ext4", Args: []string{"-L", "my home", "/dev/sde3"}, Sudo: true}.String()
	if want := "sudo mkfs.ext4 -L 'my home' /dev/sde3"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestMissing(t *testing.T) {
	got := Missing("sh", "no-such-tool-xyz")
	if !slices.Equal(got, []string{"no-such-tool-xyz"}) {
		t.Errorf("Missing = %q", got)
	}
}
