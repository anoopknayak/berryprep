package sshkey

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestEnsureCreatesAWorkingPair(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ssh", "rpi_mypi")
	line, created, err := Ensure(path, "anoop@mypi", "")
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if mode := stat(t, path).Mode().Perm(); mode != 0o600 {
		t.Errorf("private key mode = %o, want 600", mode)
	}
	if mode := stat(t, filepath.Dir(path)).Mode().Perm(); mode != 0o700 {
		t.Errorf("directory mode = %o, want 700", mode)
	}

	signer, err := ssh.ParsePrivateKey(read(t, path))
	if err != nil {
		t.Fatal(err)
	}
	public, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if string(public.Marshal()) != string(signer.PublicKey().Marshal()) {
		t.Error("public line does not belong to the private key")
	}
	if comment != "anoop@mypi" || public.Type() != "ssh-ed25519" {
		t.Errorf("type %q, comment %q", public.Type(), comment)
	}
	if got := strings.TrimSpace(string(read(t, path+".pub"))); got != line {
		t.Errorf(".pub file = %q, returned %q", got, line)
	}
}

func TestPassphraseProtectsTheKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if _, _, err := Ensure(path, "c", "open sesame"); err != nil {
		t.Fatal(err)
	}
	if _, err := ssh.ParsePrivateKey(read(t, path)); err == nil {
		t.Error("key readable without the passphrase")
	}
	if _, err := ssh.ParsePrivateKeyWithPassphrase(read(t, path), []byte("open sesame")); err != nil {
		t.Errorf("passphrase rejected: %v", err)
	}
}

func TestExistingKeyIsReusedNeverOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	first, _, err := Ensure(path, "c", "")
	if err != nil {
		t.Fatal(err)
	}
	before := read(t, path)
	second, created, err := Ensure(path, "other comment", "other passphrase")
	if err != nil || created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if second != first || string(read(t, path)) != string(before) {
		t.Error("existing key changed")
	}
}

func TestHalfAPairIsAnError(t *testing.T) {
	for _, only := range []string{"key", "key.pub"} {
		path := filepath.Join(t.TempDir(), "key")
		half := filepath.Join(filepath.Dir(path), only)
		if err := os.WriteFile(half, []byte("precious"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Ensure(path, "c", ""); err == nil {
			t.Errorf("only %s present: no error", only)
		}
		if string(read(t, half)) != "precious" {
			t.Errorf("%s was overwritten", only)
		}
	}
}

func TestAddHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ssh", "config")
	added, err := AddHost(path, "mypi", "anoop", "/home/me/.ssh/rpi_mypi")
	if err != nil || !added {
		t.Fatalf("added = %v, err = %v", added, err)
	}
	want := `Host mypi
    HostName mypi.local
    User anoop
    IdentityFile "/home/me/.ssh/rpi_mypi"
    IdentitiesOnly yes
`
	if got := string(read(t, path)); got != want {
		t.Errorf("got:\n%s", got)
	}
	if mode := stat(t, path).Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 600", mode)
	}
}

func TestAddUSBHost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if _, err := AddHost(path, "mypi", "anoop", "/k"); err != nil {
		t.Fatal(err)
	}
	added, err := AddUSBHost(path, "mypi", "10.12.194.1", "anoop", "/k")
	if err != nil || !added {
		t.Fatalf("added = %v, err = %v", added, err)
	}
	// Every Pi has the same address over USB, so host keys go by name.
	want := `
Host mypi-usb
    HostName 10.12.194.1
    HostKeyAlias mypi.local
    User anoop
    IdentityFile "/k"
    IdentitiesOnly yes
`
	if got := string(read(t, path)); !strings.HasSuffix(got, want) {
		t.Errorf("got:\n%s", got)
	}
	if added, _ := AddUSBHost(path, "mypi", "10.12.194.1", "anoop", "/k"); added {
		t.Error("added twice")
	}
}

func TestAddHostKeepsExistingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	existing := "Host work\n    User me" // no newline at the end
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AddHost(path, "mypi", "anoop", "/k"); err != nil {
		t.Fatal(err)
	}
	got := string(read(t, path))
	if !strings.HasPrefix(got, existing+"\n\nHost mypi\n") {
		t.Errorf("got:\n%s", got)
	}

	for _, taken := range []string{"mypi", "work"} {
		added, err := AddHost(path, taken, "other", "/other")
		if err != nil || added {
			t.Errorf("%s: added = %v, err = %v", taken, added, err)
		}
	}
	if string(read(t, path)) != got {
		t.Error("an existing entry was changed")
	}
}

func TestHostAliasesCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("# Host mypi\nhost = nas mypi backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if added, _ := AddHost(path, "mypi", "u", "/k"); added {
		t.Error("alias in an existing Host line was ignored")
	}
	if added, _ := AddHost(path, "my", "u", "/k"); !added {
		t.Error("partial name treated as taken")
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func stat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
