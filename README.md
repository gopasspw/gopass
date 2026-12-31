# gopass

![The gopass gopher wearing a gold padlock](docs/logo-small.png)

**The password manager for your terminal.**
Encrypted files, Git history, team sharing. No server, no account.

[Quick start](#quick-start) · [Install](#install) · [Features](#features) · [Teams](#teams-and-multiple-stores) · [Docs](docs/) · [Website](https://www.gopass.pw) · [Slack](https://join.slack.com/t/gopassworkspace/shared_invite/zt-17jl74b5x-U1OUW4ts4AQ7eAf2V4QaaQ)

[![Release](https://img.shields.io/github/v/release/gopasspw/gopass?label=release&color=0891b2)](https://github.com/gopasspw/gopass/releases/latest)
[![Build](https://img.shields.io/github/actions/workflow/status/gopasspw/gopass/build.yml?branch=master)](https://github.com/gopasspw/gopass/actions/workflows/build.yml?query=branch%3Amaster)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/gopasspw/gopass/badge)](https://securityscorecards.dev/viewer/?uri=github.com/gopasspw/gopass)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Slack](https://img.shields.io/badge/%23gopass-Slack-brightgreen)](https://join.slack.com/t/gopassworkspace/shared_invite/zt-17jl74b5x-U1OUW4ts4AQ7eAf2V4QaaQ)

![A terminal session: find a secret, copy a password, generate a new one, run a command with injected credentials and add a team member](docs/demo.svg)

## Why gopass?

gopass is a drop-in replacement for [`pass`](https://www.passwordstore.org/), the standard UNIX password manager. Same idea: **one encrypted file per secret, versioned in Git.** With a faster interface, first-class team support and the hooks you need to automate it.

- **Fast to use.** Fuzzy search, an interactive shell with tab-completion, built-in TOTP, clipboard that clears itself.
- **Built for teams.** Mount several stores into one tree and manage who can decrypt what with `gopass recipients`.
- **Yours, completely.** Plain files in a repo you host. Works offline and on air-gapped machines.
- **Scriptable.** `gopass show -o`, `gopass env`, a JSON API and documented exit codes for CI/CD.
- **Pluggable.** GPG by default, [age](docs/backends/age.md) if you prefer. Git, pure-Go Git or plain files for storage.
- **No migration.** Point gopass at your existing `pass` store and keep going.
- **Grafical User-Interface.** *Experimental* GUI available at [gopass-gui](https://github.com/gopasspw/gopass-gui)

## Quick start

### 1. Install

```shell
brew install gopass          # macOS / Linux. Other platforms: see "Install" below
```

### 2. Set up

```shell
gopass setup                 # pick a key, optionally add a Git remote
```

### 3. Use it

```shell
gopass generate web/example.com 24   # create a random 24-character password
gopass show -c web/example.com       # copy it (the clipboard clears itself)
gopass web/example.com               # short form of `gopass show`
gopass otp -c work/github            # current one-time code
gopass sync                          # pull and push every remote
```

That's it. Not starting from scratch?

| Your situation | What to run |
| --- | --- |
| Joining a team | `gopass clone git@git.example.org:team/secrets.git work` |
| Coming from `pass` | Nothing. gopass picks up `~/.password-store` on first run |
| Prefer age to GPG | `gopass setup --crypto=age` |
| Don't want Git | `gopass setup --storage=fs` |

## Install

| Platform | Command |
| --- | --- |
| macOS / Linux ([Homebrew](https://brew.sh)) | `brew install gopass` |
| macOS ([MacPorts](https://www.macports.org)) | `sudo port install gopass` |
| Debian / Ubuntu / Raspbian | **stable**: [Use our apt repository](#debian--ubuntu), **unstable**: `apt install gopass` |
| Fedora / RHEL / CentOS | `dnf install gopass` (you might need `dnf copr enable daftaupe/gopass` first) |
| Arch Linux | `pacman -S gopass` |
| Alpine | `apk add gopass` |
| Windows | `winget install -e --source winget --id gopass.gopass` · `scoop install gopass` · `choco install gopass` |
| FreeBSD / OpenBSD | `cd /usr/ports/security/gopass && make install` |
| From source | `go install github.com/gopasspw/gopass@latest` |
| Anything else | [Download a release](https://github.com/gopasspw/gopass/releases/latest) and put the binary on your `PATH` |

gopass has no hard dependencies. The default setup uses `gpg` for encryption and `git` for history, and `gopass edit` needs an `$EDITOR`. More options in [docs/setup.md](docs/setup.md).

### Debian / Ubuntu

> **Note:** Up to and including Debian *bookworm* (oldstable) the `gopass` binary package was an unrelated project. The package was retired after *bookworm* was released and our gopass binary finally entered [Debian *unstable*](https://packages.debian.org/sid/gopass) in December 2026.

If you are using Debian **unstable** you can simply install gopass using `apt`:

```shell
apt install gopass
```

If you are using any older Debian, Ubuntu or any other Debian distribution please use our APT repository until `gopass` becomes availabe in your distribution:

```shell
curl https://packages.gopass.pw/repos/gopass/gopass-archive-keyring.gpg | sudo tee /usr/share/keyrings/gopass-archive-keyring.gpg >/dev/null
cat << EOF | sudo tee /etc/apt/sources.list.d/gopass.sources
Types: deb
URIs: https://packages.gopass.pw/repos/gopass
Suites: stable
Architectures: all amd64 arm64 armhf
Components: main
Signed-By: /usr/share/keyrings/gopass-archive-keyring.gpg
EOF
sudo apt update
sudo apt install gopass gopass-archive-keyring
```

### Windows prerequisites

```shell
winget install -e --source winget --id Git.Git
winget install -e --source winget --id GnuPG.Gpg4win
```

## Everyday commands

| I want to… | Run |
| --- | --- |
| Create a secret (guided) | `gopass create` |
| Generate a password | `gopass generate work/db/prod 32` |
| Store a value I already have | `gopass insert work/db/prod` |
| Show or copy a secret | `gopass show work/db/prod` · `gopass show -c work/db/prod` |
| Read one field | `gopass show work/db/prod username` |
| Search | `gopass find github` |
| Edit in my editor | `gopass edit work/db/prod` |
| Get a one-time code | `gopass otp -c work/github` |
| See what changed | `gopass history work/db/prod` |
| Browse the tree | `gopass ls` |
| Check for weak passwords | `gopass audit` |
| Debug my setup | `gopass doctor` |
| Sync everything | `gopass sync` |
| Work interactively | `gopass` (no arguments) |

Every command, flag and [exit code](docs/exit-codes.md) is in the [command reference](docs/commands/).

## Features

| Feature | Description |
| --- | --- |
| **Git-native history** | Every change is a commit. Review, diff, roll back, auto-sync. |
| **Fuzzy search** | Type a fragment, get the entry. No exact paths needed. |
| **Teams & mounts** | Many stores in one tree, each with its own recipients. |
| **TOTP** | Generate time-based codes from the stored seed, or scan a QR code on screen. |
| **Password quality** | Offline checks for weak passwords, plus [leak checks](https://github.com/gopasspw/gopass-hibp). |
| **Multiple generators** | Random, [xkcd-style](https://xkcd.com/936/) or memorable passwords. |
| **Pluggable backends** | GPG or age. Git, go-git or plain files. |
| **Extensible** | Add your own commands via the [Go API](https://pkg.go.dev/github.com/gopasspw/gopass/pkg/gopass/api). |

See the full list on the [features page](docs/features.md).

## Teams and multiple stores

A *store* is a Git repository. Mount as many as you like into a single tree, each encrypted to exactly the people who should read it.

```shell
# join your team's store and mount it at work/
gopass clone git@git.example.org:platform/secrets.git work

# an existing member lets a colleague in (this re-encrypts the store)
gopass recipients add --store=work dana@example.org
gopass sync
```

```text
gopass
├── personal/
│   └── github.com/alice
└── work/            ← mounted team store
    ├── aws/console
    └── db/prod
```

> **Tip:** New members can import their teammates' public keys from the repository itself. No separate key exchange needed.

> **Caution:** Removing a recipient re-encrypts the store from now on, but cannot make them forget what they already read. Rotate the secrets they had access to. See the [team workflow reference](docs/usecases/team-workflows.md).

## Automation

```shell
export GITHUB_TOKEN=$(gopass show -o ci/github-token)   # password only, nothing else
gopass env db/prod psql -U admin mydb                    # secrets as environment variables
gopass env --stdin ci/registry docker login -u bot --password-stdin ghcr.io
git-credential-gopass configure --global                 # gopass as git's credential helper
```

> **Note:** Environment variables are visible to other processes of the same user. Prefer `--stdin` or `--file` when that matters. See [`gopass env`](docs/commands/env.md).

### Integrations

| Category | Integration |
| --- | --- |
| **Browser** | [gopassbridge](https://github.com/gopasspw/gopassbridge) for Firefox, Chrome and other Chromium browsers |
| **Git** | [git-credential-gopass](https://github.com/gopasspw/git-credential-gopass) |
| **Kubernetes / Terraform** | [kubectl gopass](https://github.com/gopasspw/kubectl-gopass) · [Terraform provider](https://github.com/camptocamp/terraform-provider-pass) |
| **Dotfiles / CI** | [chezmoi](https://github.com/twpayne/chezmoi) · [summon provider](https://github.com/gopasspw/gopass-summon-provider) |
| **Desktop** | [gopass-gui](https://github.com/gopasspw/gopass-gui) (**official**) · [gopass-ui](https://github.com/codecentric/gopass-ui) · [Secret Service](https://github.com/nikicat/gopass-secret-service) · [Alfred](https://github.com/gopasspw/gopass-alfred) · [Raycast](https://github.com/raycast/extensions/tree/main/extensions/gopass) |
| **Mobile** | [gopass-mobile](https://github.com/gopasspw/gopass/issues/3863) (**official**), [gpm](https://github.com/yzx9/gpm) or Pass for iOS, Password Store for Android. [Details](docs/features.md#mobile-apps) |

## How it works

A secret is a file. gopass encrypts it, commits it and keeps it in sync.

```text
~/.local/share/gopass/stores/root
├── .gpg-id                  # who can decrypt this store
├── personal/
│   └── github.com.gpg       # one encrypted file per secret
└── work/
    └── db/prod.gpg
```

| Layer | Default | Alternatives |
| --- | --- | --- |
| **Encryption** | `gpg` | [`age`](docs/backends/age.md) (experimental) |
| **Storage** | Git via the `git` binary | `gogit` (pure Go, no `git` needed), `fs` (plain files, no history) |

> **Important:** Secret **names** are not encrypted. Don't put sensitive data in them.

## Documentation

| Guide | Description |
| --- | --- |
| [Setup](docs/setup.md) | Install, prerequisites, first steps |
| [Features](docs/features.md) | Everything gopass can do, plus integrations |
| [Commands](docs/commands/) | Reference for every command |
| [Configuration](docs/config.md) | All config options |
| [Backends](docs/backends.md) | Crypto and storage backends |
| [Team workflows](docs/usecases/team-workflows.md) | Onboarding, offboarding, key refresh |
| [Security](docs/security.md) | Threat model and design decisions |
| [FAQ](docs/faq.md) | Common questions |

## Community

- **Questions?** Ask on [Slack](https://join.slack.com/t/gopassworkspace/shared_invite/zt-17jl74b5x-U1OUW4ts4AQ7eAf2V4QaaQ).
- **Found a bug?** [Open an issue](https://github.com/gopasspw/gopass/issues).
- **Want to help?** We welcome contributions. Start with [CONTRIBUTING.md](CONTRIBUTING.md).

## Credit & license

gopass is licensed under the terms of the MIT license. The full text is in [`LICENSE`](LICENSE). See the [contributors](https://github.com/gopasspw/gopass/graphs/contributors) page for everyone who made this possible.

Gopher by Vincent Leinweber, remixed from the Renée French original Gopher.
