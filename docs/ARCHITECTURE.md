# How this thing works

This is for anyone who wants to change the code and doesn't want to read all of it first. If you only want to flash a card, the README is enough.

Basically the tool does two jobs. First it collects all the answers: which card, which image, how big root should be, Wi-Fi, user and so on. Then it writes the card. These two are kept fully separate, and that is the main thing to understand. The first half never writes to the card, and the second half asks for nothing except your sudo password, right at the start. After that you can go have chai and come back.

## Following one run

Start from `cmd/rpi-provision/main.go`. There is not much in it. It checks that tools like `dd` and `sfdisk` are installed, collects a few things from the system like your home folder and timezone, and hands everything over to `internal/app`.

`app.Run` is where you should actually start reading. It calls `decide` and then `carryOut`, that's all.

`decide` gets the answers, either from the wizard or from a config file. Whichever way you go, you end up with the same `decision` struct, so the code after that doesn't know or care where the answers came from. If you are adding a new setting, remember that both paths need it. It is very easy to add it in the wizard and forget the config file, or the other way around.

`carryOut` turns that decision into a `pipeline.Job`, gets sudo, creates the SSH key and starts the pipeline. Writing a card can take longer than sudo remembers you for, so a small goroutine keeps refreshing it every minute.

Then `internal/pipeline` does the real work. It checks the image checksum, erases the card, writes the image, reads the whole thing back to verify, creates the partitions, and finally mounts them to put our config files inside. If the card is already blank, the erase step is skipped.

The order here is on purpose. Hashing the password, generating the cloud-init files and checking the image all happen before we touch the card. If something is wrong with your image, better to know while the old data on the card is still there. After the erase has started, any failure comes back with `ErrIncomplete`, which is just telling you honestly that the card is half done and you have to flash it again.

## Not wiping the wrong disk

This is the part I would ask you to be most careful with. Everything else, if it breaks, you flash the card again. If this breaks, somebody loses their data.

`device.Refusal` decides if a disk can be used at all. It has to be USB, removable, not read-only, not mounted anywhere, and there should actually be a card inside. If any one of these fails, we refuse. Because of this, built-in card readers (`/dev/mmcblk0`) don't work, since they are not USB. Yes, it is a bit annoying for people with those laptops, but I will take that over wiping somebody's main drive.

Then there is the gap between you confirming and us writing. The checksum takes a while, and in that time you could pull out the card and put in another one, and `/dev/sde` is suddenly some other disk. So just before the first write, `device.Same` checks the ID, serial number, size and partition table ID once more. If anything is different, we stop there itself.

## All commands go through one place

We don't talk to the disk directly from Go. We run the normal Linux tools, and every single one goes through the `Runner` interface in `internal/system`. Please don't call `exec.Command` from anywhere else in the program.

It looks like extra work, but we get two things out of it. Dry run is just another `Runner` which prints the command instead of running it, so what you see in a dry run comes from the same code that does the real run. And tests can pass a fake one, so most of the pipeline can be tested without root and without any card.

One thing in there looks odd if you don't know the reason. When you press ctrl+c, we don't kill the sudo commands. We can't, actually, because they run as root and we don't, so the signal is refused. What we do instead is close their pipes, and `dd` stops by itself when it has nothing more to read. Also sudo always runs with `-n`, because if it asked for a password in the middle of the TUI the whole screen would get messed up.

## What we change on the card

Raspberry Pi OS comes with cloud-init now, so we don't have to do anything clever. We put `user-data` and `network-config` on the boot partition and the Pi picks them up on first boot. All of that is in `internal/bootcfg`. It only generates text and never touches a file, which makes it easy to test.

The painful part was `/home` having its own partition, because the image is not expecting that. Three things are needed for it.

The image has the word `resize` in `cmdline.txt`, which makes root grow over the full card on first boot. That would go straight over our home partition, so we remove it. But that same word also gives the card a new disk ID, so now we have to do that ourselves, and then update `cmdline.txt` and `fstab` to match. If you see disk IDs being passed around everywhere, this is why.

Next, cloud-init should not create the user's files before `/home` is mounted. If it does, the files go into the root partition and get hidden under the mount, and you will be wondering where your SSH key went. A small systemd drop-in makes it wait.

And last, the image already has a home folder for its first user, so we copy that over to the new partition.

Coming to passwords. The Wi-Fi password has to be on the boot partition in plain text until the first boot, there is no way around it as cloud-init needs it. So we also send a small script, `cleanup.py`, which runs at the end of the first boot and removes it from there and from the logs. The Pi still keeps it on the root partition, otherwise it can't connect again after a reboot.

SSH over USB is in `usb.go`. The image has its own tool for this, `rpi-usb-gadget`, but it needs one finished boot and then a restart. We write the files ourselves so that it works from the very first boot. The file names are the same as what that tool uses, so you can still turn it off with that later. Don't rename them.

## The remaining packages

`layout` does the partition maths: you give it the card size and what the user wants, and you get back start and size for each partition. `image` opens the `.img.xz` file and finds its checksum. `config` has the settings and all the validation. `pi` is a list of models and what each one can do, so adding a new Pi is mostly one line there. `sshkey` makes the key and adds the entry in `~/.ssh/config`, and it will never overwrite something you already have. `ui` is the wizard and the progress screen, and it never touches a disk.

`layout`, `bootcfg` and `pi` don't import anything else from this project. Try to keep it that way, it saves a lot of headache.

## Testing

Most tests are plain Go tests with a fake runner. The problem with a fake is that it will happily accept a wrong flag, so `realtools_test.go` runs the real `dd`, `sfdisk` and `xz` on an ordinary file. No root needed for that one also. Then `test/integration` does the complete thing on loop devices, and that one needs sudo.

What we can't test is whether the Pi really boots. For that you need a Pi, a card and some patience. The checklist is in the README, please do go through it if you have changed anything that ends up on the card.
