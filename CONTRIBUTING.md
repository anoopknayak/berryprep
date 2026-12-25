# Contributing

Bug reports, fixes and support for more Pi models are welcome. For anything
bigger, open an issue first so we can agree on the approach before you spend
time on it.

New to the code? Read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) first.

## Reporting a bug

Include:

- the output of `rpi-provision --version` and `uname -r`, and whether you use WSL
- the Pi model and the image file name
- the full error message
- the output of the same command with `--dry-run`, if it gets that far

Remove Wi-Fi names, serial numbers and anything else private. If the tool ever
offers or writes to a disk that it should have refused, say so in the title and
add the output of `lsblk --json --bytes -O`.

## Setting up

You need Linux or WSL 2, the Go version in [go.mod](go.mod), and the packages
listed in the [README](README.md#requirements).

```sh
git clone https://github.com/anoopknayak/rpi-provision
cd rpi-provision
go build ./cmd/rpi-provision
./rpi-provision --dry-run
```

`--dry-run` never writes to the card, so it is a good way to try a change.

## Before you open a pull request

CI runs these, so run them first:

```sh
gofmt -l .                                # must print nothing
go vet ./... && go vet -tags integration ./...
go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 -tags integration ./...
go test -race ./...                       # needs a C compiler; without one, drop -race
sudo -v && go test -tags integration -v ./test/integration
```

The last one uses loop devices, not a real card. Run it for changes to
`pipeline`, `layout`, `bootcfg` or `system`.

If you change what is written to the card, also try it on a real Pi. The
[README](README.md#development) has the checklist. Say in the pull request which
model you used, or that you could not test on hardware.

## Rules for changes

- Start new behaviour with a failing test.
- Run external commands only through `system.Runner`. Otherwise dry run and the
  tests no longer see them.
- Do not loosen the checks in `device.Refusal` or `device.Same` without
  discussing it first. They are what protects people's other disks.
- Never print or log passwords, and never read them from the config file.
- Anything that can fail without the card should fail before the card is erased.
- Update the README and `config.example.toml` when options or settings change.

## Commits

Use a short subject in the imperative, and a few bullets if it needs explaining:

```text
Load and check settings

- refuse passwords and misspelt keys in config files
```

Keep unrelated changes in separate commits.

## License of contributions

By contributing you agree that your work is licensed under the project's
[MIT license](LICENSE), and you confirm that you have the right to license it
that way.
