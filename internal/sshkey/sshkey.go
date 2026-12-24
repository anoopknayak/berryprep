// Package sshkey creates the key pair and the ~/.ssh/config entry for a Pi.
package sshkey

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Exists reports whether a complete key pair is already at path. Half a pair is
// an error, since completing it would mean overwriting or guessing.
func Exists(path string) (bool, error) {
	private, err := exists(path)
	if err != nil {
		return false, err
	}
	public, err := exists(path + ".pub")
	if err != nil {
		return false, err
	}
	switch {
	case private && !public:
		return false, fmt.Errorf("%s exists without its .pub file; recreate it with: ssh-keygen -y -f %[1]s > %[1]s.pub", path)
	case public && !private:
		return false, fmt.Errorf("%s.pub exists without its private key", path)
	}
	return private, nil
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Ensure returns the public key line for path, creating the pair if needed.
func Ensure(path, comment, passphrase string) (line string, created bool, err error) {
	found, err := Exists(path)
	if err != nil {
		return "", false, err
	}
	if found {
		raw, err := os.ReadFile(path + ".pub")
		if err != nil {
			return "", false, err
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey(raw); err != nil {
			return "", false, fmt.Errorf("%s.pub: %w", path, err)
		}
		return strings.TrimSpace(string(raw)), false, nil
	}

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", false, err
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(private, comment)
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(private, comment, []byte(passphrase))
	}
	if err != nil {
		return "", false, err
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return "", false, err
	}
	line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))) + " " + comment

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", false, err
	}
	if err := create(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return "", false, err
	}
	if err := create(path+".pub", []byte(line+"\n"), 0o644); err != nil {
		return "", false, err
	}
	return line, true, nil
}

// create fails rather than replacing an existing file.
func create(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// AddHost appends an entry for host unless the file already has one.
func AddHost(path, host, user, key string) (added bool, err error) {
	return addEntry(path, host, host+".local", "", user, key)
}

// AddUSBHost appends <host>-usb for the fixed address on the USB cable. All
// Pis share that address, so the host key is remembered by name instead.
func AddUSBHost(path, host, address, user, key string) (added bool, err error) {
	return addEntry(path, host+"-usb", address, "    HostKeyAlias "+host+".local\n", user, key)
}

func addEntry(path, alias, address, extra, user, key string) (added bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if slices.Contains(hosts(string(raw)), alias) {
		return false, nil
	}
	entry := fmt.Sprintf("Host %s\n    HostName %s\n%s    User %s\n    IdentityFile %q\n    IdentitiesOnly yes\n",
		alias, address, extra, user, key)
	switch {
	case len(raw) == 0:
	case raw[len(raw)-1] == '\n':
		entry = "\n" + entry
	default:
		entry = "\n\n" + entry
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(entry)
	return err == nil, errors.Join(err, f.Close())
}

// hosts lists every name on the Host lines of an ssh config.
func hosts(config string) []string {
	var names []string
	for line := range strings.Lines(config) {
		words := strings.Fields(strings.Replace(line, "=", " ", 1))
		if len(words) > 1 && strings.EqualFold(words[0], "Host") {
			names = append(names, words[1:]...)
		}
	}
	return names
}
