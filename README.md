# berryprep

Writes Raspberry Pi OS to an SD card and prepares it for a headless first boot:
partitions, Wi-Fi, a user and key-based SSH.

```text
Pi › Image › Version › Card › Erase › Partitions › Wi-Fi › User and SSH › Summary

Partition layout
Lexar RW310 · 29.7 GiB

[█|██████████ root ██████████|████████████████ home ████████████████]

■ boot 512 MiB   ■ root 12.0 GiB   ■ home 17.2 GiB
```

- **Safe by design:** only removable USB disks that are not in use are offered,
  and nothing is erased until you type the device's name.
- **Any edition and version:** choose Lite, Desktop or Full in 64-bit or 32-bit,
  and it is downloaded for you. Or use an image you already have.
- **Verified:** the image is checked against its published checksum, and the
  card is read back after writing.
- **Separate home:** choose the size of root and home, or use the whole card.
- **Key-only SSH:** a new key pair for each Pi. SSH password login is off.
- **SSH over USB:** optionally reach a Pi Zero, 4 or 5 through a USB cable from
  the first boot, without Wi-Fi.

## Requirements

- Linux, or Windows with WSL 2, with kernel 5.15 or newer and util-linux 2.37 or
  newer. On Windows, see [Flashing from Windows](#flashing-from-windows).
- `sudo`, and these packages on Debian or Ubuntu:
  `sudo apt install dosfstools e2fsprogs fdisk openssl util-linux xz-utils`
- A USB card reader. Built-in readers (`/dev/mmcblk0`) are not supported.
- If you bring your own image: Raspberry Pi OS **Trixie from 24 November 2025 or
  later**. Older images do not use cloud-init and would ignore the settings.

## Use

```sh
go install github.com/anoopknayak/berryprep/cmd/berryprep@latest
berryprep
```

Do not start it with `sudo`; it asks for that itself. Images in the current
directory and in `~/Downloads` are offered next to the official ones.

| Option | Effect |
|---|---|
| `--os lite-arm64` | Install this edition without asking which one |
| `--os-version 2026-12-24` | With `--os`: this release instead of the latest |
| `--list-os` | List the editions and versions that can be downloaded |
| `--clear-cache` | Remove all downloaded images |
| `--image file` | Use this image file |
| `--dry-run` | Print the commands without running them |
| `--config file` | Read the answers from a file, see [config.example.toml](config.example.toml) |
| `--confirm sde` | With `--config`: erase this device without asking |
| `--format-only` | Leave an empty FAT32 card, without an operating system |
| `--sha256 sum` | Expected checksum, for images that are not official |
| `--skip-checksum` | Use an image without a known checksum |
| `--plain` | Show progress as plain lines |

Passwords are never read from the config file. They are asked for, or taken from
`RPI_USER_PASSWORD`, `RPI_WIFI_PASSWORD` and `RPI_KEY_PASSPHRASE`.

### Editions and versions

The list comes straight from Raspberry Pi's download server, so new releases
appear by themselves. Versions are release dates. Only editions that run on the
chosen Pi are offered, and *Show older versions* goes back to 24 November 2025.

The download starts after you confirm and before the card is erased. If it is
interrupted, run `berryprep` again and it continues.

Downloads are kept in `~/.cache/berryprep`, or in `$XDG_CACHE_HOME/berryprep` if
that is set, so the next card needs no download. They take 0.5 to 4 GB each.
`berryprep --clear-cache` removes them all.

## Flashing from Windows

`berryprep` runs inside WSL 2, which cannot see USB devices by itself.
[usbipd-win](https://github.com/dorssel/usbipd-win) passes the card reader from
Windows to WSL. You need a USB card reader; most built-in slots do not work.

### Set up once

1. If you do not have WSL yet, open PowerShell as administrator, run this, and
   restart if asked:

   ```powershell
   wsl --install
   ```

   If you already have it, run `wsl --update` to get a current kernel, and check
   that `wsl --list --verbose` shows version 2 for your distribution.

2. Install usbipd-win, then open a new PowerShell window so it finds the command:

   ```powershell
   winget install --interactive --exact dorssel.usbipd-win
   ```

   Or run the `.msi` from its
   [releases page](https://github.com/dorssel/usbipd-win/releases/latest).

3. In your WSL terminal, install the packages under [Requirements](#requirements)
   and `berryprep` itself, as described under [Use](#use).

### Pass the card reader to WSL

1. Put the card in the reader and plug it in. Close any Explorer windows that
   show the card.

2. Open PowerShell **as administrator** and find the reader. It is usually called
   *USB Mass Storage Device*:

   ```text
   PS> usbipd list
   Connected:
   BUSID  VID:PID    DEVICE                        STATE
   1-8    322e:2122  USB2.0 HD UVC WebCam          Not shared
   1-18   21c4:b067  USB Mass Storage Device       Not shared
   ```

   If several devices have that name, unplug the reader, list again, and see which
   one is gone. External drives and USB sticks look the same here.

3. Share it, using your own bus ID instead of `1-18`. This is remembered, also
   after a restart:

   ```powershell
   usbipd bind --busid 1-18
   ```

4. Keep a WSL terminal open, and attach the reader. This works without
   administrator rights:

   ```powershell
   usbipd attach --wsl --busid 1-18
   ```

   `usbipd list` now shows it as *Attached*, and Windows no longer sees the card.

5. In WSL, check that the card is there. Look for `usb` and the size of your card:

   ```text
   $ lsblk -o NAME,SIZE,TRAN,MODEL
   NAME    SIZE TRAN MODEL
   sdd       1T      Virtual Disk
   sde    29.7G usb  RW310
   ```

   The disks named *Virtual Disk* belong to WSL. `berryprep` does not offer them.

### Flash the card

In WSL, start `berryprep` as usual. It can download the image for you. To use one
you downloaded in Windows, look under `/mnt/c`:

```sh
berryprep --image /mnt/c/Users/<you>/Downloads/2026-12-24-raspios-trixie-arm64-lite.img.xz
```

When it says `Done`, give the reader back to Windows, or just unplug it:

```powershell
usbipd detach --busid 1-18
```

Windows may then offer to format the card, because it cannot read Linux
partitions. **Choose Cancel**, or you erase what was just written.

### If something does not work

| Problem | What to do |
|---|---|
| `usbipd` is not recognised | Open a new PowerShell window after installing it |
| `bind` reports access denied | Open PowerShell as administrator |
| `attach` says the device is not shared | Run `bind` first |
| `attach` finds no running WSL 2 distribution | Open a WSL terminal and keep it open |
| `attach` cannot connect | Allow TCP port 3240 in third-party firewalls, and turn off VPNs |
| The reader is gone after replugging or a restart | Run `attach` again. The bus ID can differ in another USB port |
| The reader is attached, but the card has size `0B` | Reinsert the card, or try the reader's other slot |
| `berryprep` finds no usable card | It prints the reason for each disk it refused |
| `ssh mypi` does not find the Pi | `mypi.local` may not resolve in WSL. Use the Pi's IP address from your router |

## SSH over USB

Choose this on the *Pi* screen, or set `model` and `[usb] ssh = true` in the
config file. It is suggested for the Zero models and optional on the 4B, 5 and
500. The Pi then appears as a USB network adapter at `10.12.194.1`:

1. Connect a **data** cable. On a Zero, use the micro-USB port nearest the HDMI
   connector, not `PWR IN`. On the others, use the USB-C port.
2. On Windows, also when you use WSL, install Raspberry Pi's
   [USB driver](https://github.com/raspberrypi/rpi-usb-gadget/releases) once.
   Linux and macOS need nothing.
3. Give the first boot a few minutes, then run `ssh <hostname>-usb`.

If it does not connect:

- Windows should list a *Raspberry Pi USB Remote NDIS* network adapter. If not,
  check the cable, the port and the driver.
- Turn off VPNs, which can block the connection.
- Connect only one Pi at a time. They all use the same address.

The port can no longer be used for keyboards or drives. The cable carries SSH,
not internet access. `sudo rpi-usb-gadget off` followed by a reboot turns USB
SSH off again, and `sudo rpi-usb-gadget on` switches to Raspberry Pi's own setup,
which can share an internet connection.

## What ends up on the card

| Partition | Contents |
|---|---|
| 1, `/boot/firmware` | As in the image, with `user-data`, `network-config` and `cmdline.txt` changed, and `config.txt` for USB SSH |
| 2, `/` | As in the image, plus a few files in `/etc`. The Pi grows the filesystem to the chosen size on first boot |
| 3, `/home` | Optional, ext4 |

The image would normally stretch root over the whole card on first boot. That is
turned off, and the card gets its own disk ID here instead.

**Until the first boot**, the Wi-Fi password is stored on the boot partition in
plain text, because cloud-init needs it. A cleanup step then removes it and the
password hash from the boot partition and the cloud-init logs. The Pi still
keeps its network settings, including the password, on the root partition.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to send changes, and
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how the code works.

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
- [ ] `ssh <hostname>-usb` works with Wi-Fi switched off, and the PC stays online
- [ ] All of this still holds after a reboot

## License

[MIT](LICENSE)
