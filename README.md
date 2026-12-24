# rpi-provision

Writes Raspberry Pi OS to an SD card and prepares it for a headless first boot:
partitions, Wi-Fi, a user and key-based SSH.

```text
Card › Erase › Partitions › Wi-Fi › User and SSH › Summary

Partition layout
Lexar RW310 · 29.7 GiB

[█|██████████ root ██████████|████████████████ home ████████████████]

■ boot 512 MiB   ■ root 12.0 GiB   ■ home 17.2 GiB
```

- **Safe by design:** only removable USB disks that are not in use are offered,
  and nothing is erased until you type the device's name.
- **Verified:** the image is checked against its published checksum, and the
  card is read back after writing.
- **Separate home:** choose the size of root and home, or use the whole card.
- **Key-only SSH:** a new key pair for each Pi. SSH password login is off.

## Requirements

- Linux, or WSL 2, with kernel 5.15 or newer and util-linux 2.37 or newer
- `sudo`, and these packages on Debian or Ubuntu:
  `sudo apt install dosfstools e2fsprogs fdisk openssl util-linux xz-utils`
- A USB card reader. Built-in readers (`/dev/mmcblk0`) are not supported.
- Raspberry Pi OS **Trixie from 24 November 2025 or later**. Older images do not
  use cloud-init and would ignore the settings.

## Use

Download [Raspberry Pi OS](https://www.raspberrypi.com/software/operating-systems/),
then install and run:

```sh
go install github.com/anoopknayak/rpi-provision/cmd/rpi-provision@latest
rpi-provision --image 2026-12-24-raspios-trixie-arm64-lite.img.xz
```

Without `--image` it looks in the current directory and in `~/Downloads`. Do not
start it with `sudo`; it asks for that itself.

| Option | Effect |
|---|---|
| `--dry-run` | Print the commands without running them |
| `--config file` | Read the answers from a file, see [config.example.toml](config.example.toml) |
| `--confirm sde` | With `--config`: erase this device without asking |
| `--format-only` | Leave an empty FAT32 card, without an operating system |
| `--sha256 sum` | Expected checksum, for images that are not official |
| `--skip-checksum` | Use an image without a known checksum |
| `--plain` | Show progress as plain lines |

Passwords are never read from the config file. They are asked for, or taken from
`RPI_USER_PASSWORD`, `RPI_WIFI_PASSWORD` and `RPI_KEY_PASSPHRASE`.

### WSL

Windows has to hand the card reader over first. In an administrator PowerShell,
with [usbipd-win](https://github.com/dorssel/usbipd-win) installed:

```powershell
usbipd list
usbipd bind --busid 1-20
usbipd attach --wsl --busid 1-20
```

`mypi.local` may not resolve inside WSL. Use the Pi's IP address instead.

## What ends up on the card

| Partition | Contents |
|---|---|
| 1, `/boot/firmware` | As in the image, with `user-data`, `network-config` and `cmdline.txt` changed |
| 2, `/` | As in the image. The Pi grows the filesystem to the chosen size on first boot |
| 3, `/home` | Optional, ext4 |

The image would normally stretch root over the whole card on first boot. That is
turned off, and the card gets its own disk ID here instead.

**Until the first boot**, the Wi-Fi password is stored on the boot partition in
plain text, because cloud-init needs it. A cleanup step then removes it and the
password hash from the boot partition and the cloud-init logs. The Pi still
keeps its network settings, including the password, on the root partition.

## Development

```sh
go test ./...                                                 # no root needed
sudo -v && go test -tags integration -v ./test/integration    # loop devices
```

Set `RPI_IMAGE=/absolute/path/to/image.img.xz` to run the loop-device test with a
real image. New behaviour starts with a failing test.

Automated tests cannot boot a Pi. Before a release, check on real hardware:

- [ ] The Pi joins Wi-Fi and `ssh <hostname>` works with the key
- [ ] `ssh -o PubkeyAuthentication=no <hostname>` is refused
- [ ] `findmnt /home` shows the third partition, and your files are on it
- [ ] `df -h /` shows the chosen root size
- [ ] `sudo grep -r '<wifi password>' /boot/firmware /var/log` finds nothing
- [ ] All of this still holds after a reboot

## License

[MIT](LICENSE)
