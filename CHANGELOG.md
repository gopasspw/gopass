# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
This project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html)
for the gopass command line interface. The Go module `pkg/gopass` follows the
best-effort stability contract in [ADR A-12](docs/adr/A-12-pkg-api-stability.md);
breaking changes there are marked `[PKG-BREAK]`. See
[docs/conventions.md](docs/conventions.md) for the commit message and changelog
conventions this file is generated from.

## [Unreleased]

## [1.18.3] - 2026-12-24

### Added

- Add autosync rate limit (#3860)
- action: improve SSH deploy-key onboarding UX in pair (#3858)

### Fixed

- Remove ANSI artifact from gopass mounts (#3859)
- create: join name parts with a slash on Windows (#3852) (#3851)
- gogit: Fix recursive delete (#3862)
- insert: accept a trailing newline when setting a key from stdin (#3854)
- insert: keep key=value arguments when reading from stdin (#3855)
- secret-service: accept unpadded DH client public keys (#3861)
- secrets: store non-string values as plain text (#3857)
- store/root: keep a secret's bytes when moving between mounts (#3850)
- tpl: keep multi-byte characters whole in truncate (#3856)
- tree: use forward slashes in FindFolder prefix (#3853)

## [1.18.2] - 2026-12-22

### Added

- api: add mount options, default path, and identity listing (#3845)
- support post-quantum age keys in pair and add migrate-pqc (#3843)

### Fixed

- age: keep the current recipients if .age-ids can't be removed (#3846)
- otp: fall back to otpauth URL counter for HOTP (#3844)

## [1.18.1] - 2026-12-20

### Added

- add pure-Go OpenPGP backend, offline QR pairing, and expanded non-CLI API (#3836)

### Fixed

- Fix pager regression (#3835)
- age: load every identity of the keyring into the agent session (#3834)
- termio: ignore the global git config in the identity tests (#3833)

## [1.18.0] - 2026-12-18

### Added

- age: expose pkg/ageagent so embedders can self-host the age agent
- age: expose the age agent launcher as pkg/ageagent (#3817) (#3510)
- age: read the identity for 'age identities add' from a file (#3801) (#3790)

### Fixed

- age: do not generate an identity when the keyring fails to unlock (#3796)
- age: generate post-quantum hybrid identities by default (#3815)
- age: remove hybrid identities and match on the identity string (#3803) (#3802)
- cli: report git-commit of gopass version like other tools (#3828)
- convert: keep the current value as head, skip unreadable history (#3795)
- convert: leave the store in place unless --move is given (#3800)
- otp: ignore spaces in bare totp and hotp secrets (#3816) (#1218)
- pwgen: clean up validators and fix max-consecutive check (#3799)
- pwgen: require every character class in strict passwords (#3789)
- secretservice: explain a refused --replace (#3805) (#3804)
- store/leaf: keep a secret's bytes when re-encrypting it (#3798)
- stricter handling of store content, config scopes and backend input (#3808)

### Changed

- **BREAKING** config: enforce default-deny on repository-tracked `<store>/config` and `config.worktree` files and ignore local `[include]`/`[includeIf]` directives; store configs may only supply `create.default-username` or monotonically tighten safe protective settings (`core.readonly`, `show.safecontent`, `recipients.check`, `generate.strict`, `generate.symbols`, higher `generate.length`/`pwgen.xkcd-len`, additive `show.hidden-keys`), while all other security, crypto, mount, backend, editor, hook, clipboard, and display settings are read exclusively from user, system, and environment configuration (use `store.<mount>.<key>` in `~/.config/gopass/config` for per-mount overrides)
- **BREAKING** convert: require explicit confirmation (or `--yes`) before converting a store between backends even in non-interactive mode
- **BREAKING** debug: require explicit `GOPASS_DEBUG_LOG_SECRETS=1` or `true` (case-insensitive) to enable secret logging; values such as `0`, `false`, `no`, or `off` no longer enable it
- **BREAKING** env: block overwriting security-sensitive environment variables (`PATH`, `LD_*`, `DYLD_*`, `GOPASS_*`, `GNUPGHOME`, `HOME`, `SHELL`, `IFS`, and related loader/runtime variables) from secret keys unless `--allow-reserved` is passed, enforce POSIX identifier syntax, and fold case consistently on Unix
- **BREAKING** insert: require confirmation (or `--force`) before overwriting an existing key with `gopass insert <secret> <key>`
- **BREAKING** passkey: default `passkey.discover-all-mounts` to `false` (scoping discovery to `passkey.prefix` unless opted in), and require confirmation (or `--force`/`--yes`) before exporting unencrypted passkeys via `gopass passkey export`
- **BREAKING** plain: require `GOPASS_DISABLE_ENCRYPTION=true` to use the unencrypted `plain` crypto backend
- **BREAKING** process: require `--allow-path` (or explicit `--allow-all`) so templates fail closed unless a secret prefix scope is granted
- **BREAKING** recipients: enable `recipients.check` by default with Trust-On-First-Use (TOFU) versioned hash pinning across root and subdirectory recipient files, and make `gopass recipients ack` display recipient diffs and prompt interactively (iterating all stores when `--store` is omitted) before updating pins
- **BREAKING** require an interactive TTY for REPL mode rather than executing commands from piped stdin
- **BREAKING** storage: disable filesystem auto-detection for experimental storage backends (`cryptfs`, `fossilfs`, `jjfs`); select them explicitly via user-local `storage.backend` or `--storage`
- **BREAKING** templates: disable cross-secret lookup functions (`get`, `getpw`, `getval`, `getvals`) by default in repository-tracked store templates (`.pass-template` and `.gopass/create/*.yml`); users can opt in via user-only `templates.read-secrets` (recipient-scoped) or `templates.read-all-secrets`
- [PKG-BREAK] pkg/gopass/secrets/secparse: change `MustParse` parameter type from `testing.TB` to `secparse.TestingTB` so production binaries importing `secparse` do not link the `testing` package (`*testing.T`, `*testing.B`, and `testing.TB` still satisfy `TestingTB`)
- [PKG-BREAK] pkg/gopass/secrets: `YAML.SetPassword` rejects values containing newlines, `YAML.Bytes` preserves YAML v3 scalar strings and key order instead of coercing YAML 1.1 octals, and `YAML.Get` uses bounded nested path lookup (`a.b`, `a/b`, `a[0].b`) in place of `yamlpath`
- [PKG-BREAK] pkg/passkey: `Store.Put` refuses silent credential overwrites and sign-count downgrades (use `Store.PutOverwrite` when overwriting), and cross-mount discovery is disabled by default unless `passkey.discover-all-mounts` is enabled
- generate: emit a warning when generating passwords shorter than 12 characters ([ADR A-06](docs/adr/A-06-minimum-password-length.md))

### Security

- **BREAKING** harden store trust boundaries, completions, templates, and daemons (#3812) (#3808)
- action: harden `gopass env` against overwriting security-sensitive environment variables, require an interactive TTY for REPL mode, prevent silent data loss and unconfirmed conversions in store maintenance (`fsck`, `convert`, `edit`, `merge`, `move`, `binary`), and sanitize untrusted terminal control/Bidi sequences in CLI output
- age: harden agent Unix-socket creation, ownership/symlink checks, peer-credential verification (`SO_PEERCRED`/`LOCAL_PEERCRED`), Windows per-user DACLs, connection bounds/timeouts, launcher environment hygiene, disk cache permissions, GitHub SSH key fetching, and post-quantum/keyring lifecycle checks
- audit: render HTML audit reports with `html/template`, neutralize spreadsheet formula prefixes in CSV exports, fix HIBP offline dump binary-search boundaries, bound HIBP API worker concurrency and gzip decompression sizes, and scrub full SHA-1 hashes from debug logs
- build: enable `-buildmode=pie` on supported GoReleaser targets, harden CI workflows and container image builds, and enforce `-race`, `gosec`, and `govulncheck` gates
- clipboard: upgrade `gopasspw/clipboard` to `v0.0.6` for native macOS concealed pasteboard writes and Windows clipboard-history exclusion hints, fix `gopass unclip --force`, detach `unclip` properly on Windows, track predecessor daemons via PID files, strip sensitive env vars, and harden pager execution
- completion: treat dynamic completion candidates as literal strings in Bash, Zsh, Fish, and OpenBSD ksh without shell evaluation and strip control characters
- debug: require explicit `GOPASS_DEBUG_LOG_SECRETS=1` or `true`, create debug logs with `0o600` symlink-safe opens, and scrub secrets, CLI arguments, URL credentials, OTP seeds, and clipboard hashes from debug logs and errors
- deps: upgrade `golang.org/x/net` and bound IDNA hostname length in passkey origin normalization; replace `yamlpath` with bounded `go.yaml.in/yaml/v3` parsing
- gogit: harden `git credential fill` input validation, avoid persisting credentials into `.git/config`, block plaintext `http://` credentials unless `gogit.allow-insecure-http` is explicitly enabled, redact URL credentials from logs, guard clone/pull against symlink overwrites, and suppress Git hooks during CLI commit signing
- gpg: enforce mandatory key expiration, revocation, validity, and encryption-capability checks even under `gpg.always-trust=true` (now user-configurable via `gpg.always-trust`), fail closed on key-listing errors, verify `.public-keys/` fingerprints before import, and harden decrypt invariants, parser bounds, and Argon2 parameter concurrency
- notify: scope Windows desktop notifications to the current user session, sanitize D-Bus Pango markup and notification arguments, and harden icon cache writes against symlinks
- passkey: harden WebAuthn key validation, CXF import/export bounds and symlink checks, consent prompts, sign-count concurrency, and mount isolation
- secret-service: enforce D-Bus prefix isolation, prevent aliasing the volatile `session` collection onto persistent storage, isolate `_ss_*` metadata keys, enforce `Locked` state on reads and mutations, use constant-time PKCS#7 validation with explicit DH/AES key zeroization and post-`Close` rejection, and fix daemon concurrency races
- store: enforce strict store-root path containment, symlink boundary checks, `0o600` secret file permissions, `--` option separators across VCS/RCS commands, symlink-safe `Shred()`, and `cryptfs` locking/integrity fixes; synchronize `pkg/gopass/api` for concurrent daemon callers and remove `testing` from production binary dependencies
- tempfile: verify `TMPFS_MAGIC` on Linux `/dev/shm` (warning on persistent fallback), unmount macOS ramdisks reliably under context cancellation, trap `SIGINT`/`SIGTERM`/`SIGHUP`, enforce `exec.LookPath` and Vim leak-prevention flags (`nomodeline`) on all platforms including Windows, and fix terminal progress-bar races and console echo restoration
- updater: bind expected release version and exact asset filename into GPG-signed checksum verification and restrict HTTP redirects, allowed hosts, and response sizes

## [1.17.8] - 2026-12-10

### Fixed

- age: ask again for a wrong keyring passphrase (#3781)
- age: send plugin messages to stderr and ask plugin PINs through pinentry (#3777)
- notify: harden notifications (#3784)
- otp: do not keep generating HOTP codes in an interactive terminal (#3771)
- passkey: harden key validation, terminal prompts, and global flags (#3775)
- show: properly render newlines with `show.safecontent=true` (#3782)

## [1.17.7] - 2026-12-07

### Fixed

- clone: exit non-zero when the cloned repo is not a password store (#3769)
- editor: read edit.editor from per-user config only (#3773)
- harden recipient ID handling (#3772)
- mount: fail with an error when removing a mount fails (#3767)
- recipients: do not add a recipient whose public key failed to import (#3768)
- setup: export public key with mode 0644 instead of 0o6444 (#3770)

## [1.17.6] - 2026-12-06

### Added

- [PKG-BREAK] passkey: store and use passkeys (WebAuthn credentials) (#3709) (#3565)

### Changed

- [PKG-BREAK] pkg/passkey: The package was reworked into a complete WebAuthn authenticator. `CreateCredential`, `Credential.GetAssertion`, `CredentialFlags`, `ClientData.CredType` and `Response` are gone. Use `Authenticator.Register` and `Authenticator.Authenticate` to perform ceremonies, or `New`, `Credential.Attest` and `Credential.Assert` to create and use a credential directly. `Credential` no longer exposes an `*ecdsa.PrivateKey` but a `crypto.Signer`.

### Fixed

- Limit process to allowed paths (#3763)
- age: fall back to /dev/tty and pass ttytype/lc-ctype to pinentry (#3728) (#1879)
- completion: complete secret arguments in fish for cat and aliases (#3729)
- completion: do not call missing helpers when bash script runs in zsh (#3737)
- completion: preserve secret paths in OpenBSD ksh (#3757)
- gitfs: disable SSH ControlPath on Android/Termux and use dynamic TMPDIR (#3731) (#2856)
- gpg: accept exit status 2 when decryption reports DECRYPTION_OKAY (#3727) (#2973)
- gpg: preserve subkey fingerprints and usability across recipients, encrypt, and fsck (#3730) (#1107, #909)
- gpg: surface libgpg-error source on decryption failure (#3732) (#2523)
- store: validate the destination secret name when linking (#3755)
- sync: print the store sync message once (#3761)
- sync: suppress success output after store failures (#3758)

## [1.17.5] - 2026-11-22

### Added

- age: allow custom recipients cache expiration in seconds (default 30h) (#3721)
- backend: add pure-Go go-git storage backend (#3657)
- gpg: make the GPG invocation deadline configurable via gpg.timeout (#3675) (#3673)

### Fixed

- age: match full bech32 HRP prefixes when parsing recipients (#3711) (#3708)
- age: refresh identity recipient cache on keyring unlock (#3696)
- age: select public recipients for plugin identities (#3660) (#3446)
- audit: skip symlinked secrets (#3680) (#2552)
- ci: Clean up GHA workflows (#3710)
- clipboard: bump clipboard dependency for macOS base64 fix (#3714) (#3700)
- completion: split token and description in bash completion (#3663)
- doctor: drop age binary check (#3679) (#3676)
- fsck: restrict --store and path filters to matching stores (#3707) (#3703)
- fscopy: reject store filesystem paths and handle directory targets (#3720) (#2767)
- fscopy: respect store directory boundaries (#3706)
- gogit: validate remote tree paths before diffing (#3672)
- gpg: harden decryption key matching during clone (#3717) (#3028, #3460)
- keep broken symlinks from aborting store listing (#3683) (#2798)
- recipients: rollback recipients file when git commit fails (#3719) (#2180)
- secretservice: export every object before acquiring the bus name (#3662) (#3661)
- setup: only print key unlock notice when age prompts for passphrase (#3715) (#2862)
- setup: reject non-empty remotes on init and handle empty remote clones (#3722) (#2779, #2815)
- show: send status, search, and header messages to stderr (#3716) (#2667)
- store/root: include root store in concurrency calculation (#3713) (#1017)
- store: reject secret names matching a mount point (#3718) (#2979)

### Security

- editor: disable swap, backup, and undo files in vim and nvim  (#3712) (#3702)
- editor: disable swap, backup, undo, and state files in vim and nvim (#3702)

## [1.17.4] - 2026-10-10

### Added

- age: Add `hello` capability negotiation to the age agent protocol (#3624)
- age: Report the time left until auto-lock in `gopass age agent status`
- age: add hello capability negotiation to the age agent (#3634)
- age: log received identities via out.Secret (#3630) (#3625)
- age: report auto-lock countdown in `age agent status` (#3656)
- age: support hardware-backed keyring unlocking (#3648) (#3644)
- secret-service: add Linux Secret Service daemon (#3434) (#3607)
- show: Add `show.password` config option to display only the password by default (#3621)
- show: add show.password config option (#3621) (#3623)

### Fixed

- Mitigate path-traversal gap in Store.Link (#3649)
- Remove capslock (#3647)
- age-agent: redact sensitive protocol lines from debug logs (#3625) (#3508)
- age: cache unlocked SSH identities in agent (#3646)
- age: honor preferred identity order during decryption (#3643) (#3632)
- age: prevent agent panic when decrypting plugin identities (#3633)
- ls: Hide template-only folders from flat listing (#3650)
- msi: add install dir to user PATH (#3588) (#3622)

### Security

- fs: reject symlinked store entries escaping the store root (#3654)

## [1.17.3] - 2026-09-22

### Changed

- deps: move HIBP client into pkg/hibp to break the module cycle (#3603)

### Fixed

- age: send waiting on plugin message to stderr (#3613)
- config: Avoid overwriting the config when there is no need (#3602) (#3593)
- tempfile: avoid hdiutil deprecation warning on macOS 27 (#3610)

## [1.17.2] - 2026-09-10

### Fixed

- Remove GPG_FINGERPRINT from goreleaser config
- Revert to goreleaser 2.11.2 so we can keep on Go 1.25
- ci: Fix broken script snippet in release workflow

## [1.17.1] - 2026-09-09

### Added

- api: Add new AuditList method (#3594)
- create: support passwordless / SSO login profiles (#3493)

### Fixed

- ctxutil: restore password callback hook for embedded age prompts (#3590)
- store: Fix reencrypt when adding recipients (#3595) (#3473)

## [1.17.0] - 2026-08-30

### Added

- Add --safe flag to set safecontent on demand (#3318)
- Add --stdin, --file, and --exec modes to gopass env
- Add JSON output to audit, list, find, and recipients commands (I-3)
- Add gopass doctor diagnostic command (I-4)
- Add show.fuzzysearch config and --nofuzzysearch flag to control automatic fuzzy lookup in show
- Add show.hidden-keys config option for customizable safecontent redaction (I-5)
- Add stable structured exit codes; --exit-codes flag lists all codes (I-2)
- add configurable show.hidden-keys for safecontent redaction
- changelog: migrate to Keep a Changelog 1.1.0 (#3506) (#3414)
- env: add --stdin, --file, and --exec modes to gopass env
- gpg: support v5/v6 PGP keys with 64-character fingerprints (#3496)
- machine-readable JSON output (I-3)
- pwgen: add memorable generator support (#3494)
- show: add configurable fuzzy-search fallback toggle (#3449)
- structured exit codes (I-2)
- support -c=N to copy specific line to clipboard (#3386)

### Changed

- Define pkg/gopass API stability contract: best-effort stable policy with [PKG-BREAK] changelog tag and minimum deprecation window (A-12)
- Fix documentation vs. implementation mismatches in config.md, show.md, find.md, generate.md, secrets.md, and ARCHITECTURE.md
- Fully document wizard template format, attribute types, and file naming convention (I-7)
- Protect autosyncLastRun with a mutex (S-6)
- Replace context-key config system with typed structs (A-2)
- Replace sort.Strings with slices.Sort throughout (S-3)
- Split Action handler into focused handler types (A-1)
- Standardize XKCD password generator flag names to --xkcd-sep, --xkcd-lang etc. (U-4)
- Unified secret name validation rejects path traversal and consecutive slashes (I-1)
- action: split Action god object into focused handler types (A-1)
- age: share identity file parsing (#3559)
- ctxutil: replace context-key config system with typed structs (A-2)

### Deprecated

- Surface GOPASS_AUTOSYNC_INTERVAL deprecation as a visible warning (U-7)

### Removed

- Remove cryptic -t alias from --force-regen in generate (U-6)
- Remove misleading --force / -f aliases from --unsafe in show and find (U-1)

### Fixed

- Add thread safety to SSH identity cache (M-3)
- Avoid NPE when attempting to edit a non-existing secret (#3489)
- CI: moving to go 1.25 (#3322)
- Configure .gitattributes based on the backend (#3427) (#3409)
- Correctly honor show.safecontent overrides in substores (#3337)
- Default audit output to summary when no format flag is given (B-7)
- Disable grype, the builder seems to be broken (#3463)
- Fix autoSync debounce timestamp to update on success instead of failure (B-2)
- Fix convert backend name in error messages (B-5, B-6)
- Fix create wizard maximum-length check (B-3)
- Fix grep match and error counters in audit summary (B-1)
- Fix queue goroutine leak and Add() post-Close() panic (B-8)
- REPL tab-completion for entries with spaces (#3360)
- Support HW Age identities (#3389) (#3387)
- Support strict character class enforcement in create templates (#3352) (#3350)
- Update fish completion to remove warning (#3339)
- add case-insensitive secret name normalization (#3390) (#2837)
- add hidden pull and push commands (#3532)
- address A-5, S-1, S-2, S-3, S-4, S-6 and I-1 from code quality audit
- address CLI/UX issues from code quality audit
- address all confirmed bugs from code quality report
- age-agent: handle AGE-PLUGIN-* identities to fix 'malformed secret key: mixed case' error (#3397)
- age: deterministically order identities for decryption (#3566) (#3393)
- age: expand ~/ in age.ssh-key-path (#3474)
- age: only encrypt for recipients in .age-recipients (#3564) (#3392)
- age: raise agent scanner buffer limit to handle large decrypt payloads (#3529) (#3508)
- age: recover agent on missing identities, not only when locked (#3488)
- age: send agent identities space-separated on a single line (#3509)
- backend: add storage.backend config key to lock backend selection (#3332) (#3398)
- clip flag (-c) for cli/v3 GenericFlag compatibility (#3448)
- config: restore sub-store fallback for core.exportkeys (#3379)
- copy: preserve directory structure when copying with trailing slash (#3396)
- docs: removing reference to invalid 'gopass binary' command, and adding docs for 'fsmove' and 'fscopy' (#3321)
- drain background queue before exiting on failure (#3528)
- eliminate audit, queue, and test initialization races (#3540)
- fix lint issues and update tests for removed show -f/--force alias
- gpg: make identity selection deterministic (#3577)
- highlight linked secrets in ls output (#3536)
- honor core.autopush during root-store move operations (#3535)
- pwgen: remove math/rand fallback (#3531)
- queue: fix Idle() TOCTOU race and Add() post-Close() panic
- recover from panic during shell completion with unknown flags (#3388)
- require --age-sshkeys (or age.sshkeys config) to access ~/.ssh (#3525) (#3522)
- restore clip flag through fuzzy search in show command (#3466)
- secparse: replace panic in MustParse with testing.TB.Fatalf (#3420)
- setup: rename --alias/--create to --team/--create-team (#3568) (#3497)
- setup: suppress auto-commit in gitfs when setup remote is specified (#2901) (#3391)
- store mount paths relative to home dir for cross-platform portability (#3439) (#2897)
- tempfile: mount macOS ramdisk read-write (#3527)
- todos: resolve all stale TODOs from S-5
- update bash completion flag for urfave/cli/v3 compatibility (#3441) (#3440)
- updater: cap archive/icon extraction writes and surface oversize errors (#3530)
- use imperative mood in generated commit messages (#3492) (#1222)
- warn when recipient key is expired or unusable during encryption (#3443) (#2885)

### Security

- Bound symlink traversal to store root (H-2)
- Fix path traversal vulnerability in fs storage layer (C-1)
- Restrict template engine secret access and fix error information leakage (H-1)
- Validate editor binary path before invocation (H-3)
- Warn on env command secret exposure via environment variables (C-2)
- bound symlink walk to store root (H-2)
- document and warn on env command secret exposure (C-2)
- fix path traversal in fs storage layer (C-1)
- restrict template engine secret access and fix error leakage (H-1)
- validate editor binary exists before invocation (H-3)

## [1.16.1] - 2025-12-13

* chore(deps): bump actions/checkout from 5.0.0 to 6.0.0 (#3299)
* chore(deps): bump actions/setup-go from 6.0.0 to 6.1.0 (#3300)
* chore(deps): bump anchore/sbom-action from 0.20.9 to 0.20.10 (#3296)
* chore(deps): bump anchore/scan-action from 7.1.0 to 7.2.1 (#3298)
* chore(deps): bump docker/metadata-action from 5.8.0 to 5.10.0 (#3297)
* chore(deps): bump github/codeql-action from 4.31.2 to 4.31.6 (#3295)
* chore(deps): bump golangci/golangci-lint-action from 9.0.0 to 9.1.0 (#3302)
* chore(deps): bump step-security/harden-runner from 2.13.1 to 2.13.2 (#3301)
* fix(config): use the config propery generate.strict as default value for Strict rules (#3303)
* fix: Fix version check against latest release (#3292)

## [1.16.0] - 2025-11-12

* [BUGFIX] reorg: List all secrets instead of just top-level folders (#3245)
* [chore] Add capability and vulnerability checks (#3266)
* [chore] Initial fixes and added a warning for CryptFS and JJFS (#3270)
* [chore] Logging improvements (#3273)
* [chore] Run linux builds with multiple Go versions (#3272)
* [fix] Correctly handle IsGitCommit false in store.Move (#3246)
* [fix] Drop Go 1.23 (#3274)
* [fix] Fix clipboard issues (#3267)
* [fix] Fix version check (#3268)
* chore(deps): bump actions/cache from 4.2.4 to 4.3.0 (#3263)
* chore(deps): bump actions/setup-go from 5.5.0 to 6.0.0 (#3262)
* chore(deps): bump actions/upload-artifact from 4.6.2 to 5.0.0 (#3281)
* chore(deps): bump anchore/sbom-action from 0.20.5 to 0.20.6 (#3258)
* chore(deps): bump anchore/sbom-action from 0.20.6 to 0.20.9 (#3284)
* chore(deps): bump anchore/scan-action from 6.5.1 to 7.0.0 (#3264)
* chore(deps): bump anchore/scan-action from 7.0.0 to 7.1.0 (#3280)
* chore(deps): bump docker/login-action from 3.5.0 to 3.6.0 (#3260)
* chore(deps): bump github/codeql-action from 3.30.0 to 3.30.5 (#3261)
* chore(deps): bump github/codeql-action from 3.30.5 to 4.31.2 (#3282)
* chore(deps): bump msys2/setup-msys2 from 2.28.0 to 2.29.0 (#3257)
* chore(deps): bump ossf/scorecard-action from 2.4.2 to 2.4.3 (#3259)
* chore(deps): bump sigstore/cosign-installer from 3.10.0 to 4.0.0 (#3283)
* chore(deps): bump sigstore/cosign-installer from 3.9.2 to 3.10.0 (#3255)
* chore(deps): bump step-security/harden-runner from 2.13.0 to 2.13.1 (#3256)
* chore: Update golangci-lint (#3287)
* docs: Add GoDoc to pkg and improve markdown files (#3251)
* feat(age): Add unlock command to age agent (#3244)
* feat: Add cryptfs storage backend for filename encryption (#3249)
* feat: Clone remote on init (#3247)
* fix: Fix release helper and update capabilities for caplos (#3288)

## [1.15.18] - 2025-09-19

* [fix] Enable Windows builders (#3237)
* [fix] Fix recipient check error (#3235)
* [fix] Update gitconfig to v0.0.3 to pull in Windows fixes (#3236)
* [fix] Use Go 1.24 instead of Go 1.25 (#3226)
* docs: Add note about pass compatibility (#3229)
* feat: Add reorg command (#3232)
* feat: Allow to customize commit messages (#3231)
* feat: Improve usability of 'gopass mounts add' command (#3238)
* fix(config): Make core.exportkeys handling consistent (#3228)
* fix(gpg): Opportunistic key comparison on import (#3230)

## [1.15.17] - 2025-09-15

* [BUGFIX] Fix --force flag in recipients add (#3173)
* [chore] Add tests and comments for hasPwRuleForSecret (#3162)
* [chore] Automatically approve and merge dependabot PRs (#3220)
* [chore] Bump github.com/gopasspw/clipboard to v0.0.3 (#3219)
* [chore] Disable updating gopasspw.github.io (#3184)
* [chore] Expose gopass env in help (#3158)
* [chore] Fix hardened runner (#3196)
* [chore] Update Go versions (#3139)
* [chore] Update dependencies (#3197)
* [feat] Add Jujutsu storage backend (#3202)
* [feat] Honor generator options in the create workflow (#3149)
* [fix] Add workaround for pre-release test failures (#3198)
* [fix] Disable Windows tests (#3204)
* [fix] Fixes creation template lookup on Windows (#3157)
* [fix] avoid length prompt when input is within rule boundary (#3159)
* [fix] skip redundant confirmation when --edit is used (#3161)
* [fix] use WritePassword for secure write (#3200)
* [testing] use `/usr/bin/env cat` instead of `/bin/cat` (#3160)

## [1.15.16] - 2025-04-21

* [BUGFIX] Allow use of trailing slash for cp/mv command (#3080)
* [BUGFIX] Check if any usable key matches on clone (#3027)
* [BUGFIX] Fixed max length check for strings in create/wizard (#3056)
* [BUGFIX] Fixed password not saving to clipboard with safecontent and autoclip true (#3053)
* [BUGFIX] replace return of wrong error variable (#3015)
* [ENHANCEMENT] Add support for autocompletion with flags in REPL mode (#3057)
* [ENHANCEMENT] Make it possible to override `show.autoclip` (#3082)
* [FEATURE] Add option -r/--regex to find (#3083)
* [UX] Make single store sync more intuitive / verbose (#3076)
* [bugfix] Don't check for autosync on manual triggered sync (#3026) (#3029)
* [chore] Add keep-sorted linter (#3130)
* [chore] Add tpl func tests and fix two small issues (#3058)
* [chore] Do not run linters twice (#3119)
* [chore] Migrate goreleaser config to v2 (#3122)
* [chore] Migrate to golangci-lint v2 (#3104)
* [chore] Move gitconfig to their own repo (#3131)
* [chore] Move set from internal to pkg (#3129)
* [chore] Update dependencies (#3120)
* [feat] Add conditional includes for gitconfig (#3128)
* [feat] Add unconditional includes for gitconfig (#3127)
* [feat] Remove expensive and unmaintained zxcvbn-go strength checker (#3133)
* [feat] Replace clipboard library to support wl-copy args (#3123)
* [fix] Add LICENSE, Changelog, manpage and shell completions to deb and (#3121)
* [fix] Fix a flaky test (#3137)
* [fix] Fix debug.ModuleVersion (#3079)
* [fix] Fix test failure due to ambient variables (#3135)
* [fix] Fix test regressions (#3116)
* [fix] Fix this annoying test
* [fix] Include git commit hash in tarballs (#3124)
* [fix] Relase fixes (#3136)
* [fix] Update Makefile and fix lint violations (#3134)

## [1.15.15] - 2024-11-24

* [BUGFIX] Replace ~ with user homedir if `$GOPASS_HOMEDIR` is not set (#2961)
* [CLEANUP] Replace experimental `maps` and `slices` with stdlib (#2993)
* [CLEANUP] remove unreachable code (#2977)
* [DEPRECATION] Remove references to deprecated rand.Seed (#2953)
* [ENHANCEMENT] Allow for whitespace-trailing passwords (#2873) (#2954)
* [FEATURE] Adding support for `age.Plugin` identities (#2960)
* [FEATURE] Allow for non-interactive age setup (#2970)
* [FEATURE] Ask for setup if not initialized (#2975)
* [bugfix] Copy with trailing slash at destination. (#2966)
* [chore] use the same version of golangci-lint (#2948)

## [1.15.14] - 2024-08-03

* [bugfix] Fix parsing of key-value pairs according to the gitconfig (#2911)
* [chore] Update dependency to github.com/cenkalti/backoff/v4 (#2864)
* [chore] Update dependency to github.com/godbus/dbus/v5 (#2860)
* [chore] Update dependency to github.com/google/go-github/v61 (#2863)
* [chore] Update dependency to github.com/xhit/go-str2duration/v2 (#2865)
* [chore] Update hashicorp/golang-lru to v2 (#2859)

## [1.15.13] - 2024-04-06

* [bugfix] Default to true for core.exportkeys even in substores (#2848)
* [bugfix] Do not report findings with severity none in audit summary (#2843)
* [bugfix] Fix loading of git configs (#2849)
* [chore] Update dependencies (#2850)
* [chore] Use clean filepath in all of the fs.Set operation (#2846)
* [chore] use the same version of golangci-lint (#2841)
* [feat] Add an multi-line input type to the create wizard (#2847)
* [feat] Add option to disable notification icon (#2845)
* [feat] Add verbosity levels to the debug package (#2851)
* [fix] Disble safecontent parsing if noparsing is requested (#2855)
* [fix] Pass remote, if given, to local init as well (#2852)

## [1.15.12] - 2024-03-17

* [BUGFIX] Use 'en' as default language for the xkcd generator (#2793)
* [DOCUMENTATION] Fix typo: initilize -> initialize (#2796)
* [bugfix] Bring back audit summary (#2820)
* [bugfix] Do not abort saving if the OTP counter is aborted (#2775)
* [bugfix] Fix NPE when using recipients completion (#2823)
* [bugfix] Warn if trying to use fscopy inside the store (#2832)
* [chore] Upgrade to Go 1.22 (#2805)
* [cleanup] Add better logging in case no owner key is found (#2748)
* [feat] Add .gopass-audit-ignore support to ignore secrets from audits (#2822)
* [feat] Allow supression of password generation in create templates (#2821)
* [ux] Add hint that computing recipients takes some time (#2833)
* [ux] Do not show create type chooser if only one exists (#2752)

## [1.15.11] - 2023-12-01

* [bugfix] Disable multi-line description for deb packages (#2729)
* [bugfix] Fix writes to global config from tests (#2727)
* [bugfix] Workaround for goreleaser/nfpm#742 (#2732)
* [feature] Allow setting autosync.interval in different time units (#2731)

## [1.15.10] - 2023-11-25

* [BUGFIX] Allow to move shadowed entries into their own folder (#2718)
* [BUGFIX] Try to always honor local config for mounts (#2724)
* [chore] Add OSSF scorecard link and improve security posture (#2704)
* [chore] Update goxkcdpwgen dependency to include my PR (#2722)
* [chore] Update grype workflow and pin Docker base images (#2706)
* [cleanup] Add package description (#2702)
* [feature] Add new pwgen options to capitalize and include numbers in (#2703)

## [1.15.9] - 2023-11-18

* [BUGFIX] Disabling the OTP snip screenshot feature on OpenBSD (#2685)
* [CLEANUP] Migration of options to more appropriate sections (#2681)
* [bugfix] Improve git version parsing (#2690)
* [bugfix] Remove leading and trailing slashes from mounts (#2698)
* [enhancement] Add blake3 to the template functions (#2693)
* [enhancement] Add input validation to block illegal mount points (#2672)

## [1.15.8] - 2023-09-11

* [BUGFIX] Use goreleaser build for crosscompile (#2635)
* [bugfix] Allow fsck to check a single secret (#2659)
* [bugfix] Do not remove unused keys on import by default (#2657)
* [bugfix] Fix parsing of large secrets (#2654)
* [chore] Update dependencies (#2660)
* [docs] add/update choco, scoop, winget instructions (#2647)
* [feat] Add --store option to gopass fsck (#2658)
* [feat] Add XCKD pwgen config options (#2651)

## [1.15.7] - 2023-08-04

* [BUGFIX] Fix build issues on various non-Linux platforms (#2630, #2633)

## [1.15.6] - 2023-07-30

* [DOCUMENTATION] fix Arch Linux package url (#2598)
* [BUGFIX] Only show desktop notifications if there are changes (#2627)
* [ENHANCEMENT] Add a global nosync flag (#2626)
* [BUGFIX] Correctly handle multiline secrets (#2625)
* [ENHANCEMENT] Add screen parsing for OTP QR codes (#2597)

## [1.15.5] - 2023-04-07

* [CLEANUP] Use Go1.20 (#2567)
* [ENHANCEMENT] Add internal pager (ov). (#2510)

## [1.15.4] - 2023-02-12

* [BUGFIX] Also accept lower case CTE headers. (#2539, #2518)
* [BUGFIX] Commit changes to mount config changes. (#2542, #2530)
* [BUGFIX] Do not restrict pwlen when maxlen is zero. (#2537, #2536)
* [BUGFIX] Fix fossilfs sync (#2549, #2516)
* [BUGFIX] Fix recipients check for age. (#2545, #2544)
* [BUGFIX] Hide harmless git error messages. (#2547, #2543)
* [BUGFIX] Improve error handling for gopass convert (#2548, #2520)
* [ENHANCEMENT] Add edit.auto-create (#2538)

## [1.15.3] - 2023-01-07

* [BUGFIX] Check recipients before launching editor. (#2488, #1565)
* [BUGFIX] Fix possible concurrency issues in fsck. (#2486, #2459)
* [BUGFIX] Honor core.autosync (#2497, #2495)
* [BUGFIX] Honor fuzzy search abort (#2491, #2490)
* [ENHANCEMENT] Add nicer gopass audit HTML output (#2508)
* [ENHANCEMENT] Check recipients before adding a new one. (#2487, #1918)
* [ENHANCEMENT] Do not enforce lower case keys (#2489, #1777)
* [ENHANCEMENT] Do not rewrite ~. (#2496, #2083)
* [ENHANCEMENT] Rewrite gopass audit. Add HTML and CSV (#2506, #2504)
* [ENHANCEMENT] gitconfig: Support MultiVars (#2476, #2457)

## [1.15.2] - 2022-12-18

* [BUGFIX] [gitconfig] Properly parse Key-Value pairs with (#2482, #2479)
* [ENHANCEMENT] Add --force-regen flag to generate (#2475, #2474)
* [ENHANCEMENT] Add recipients hash checking. (#2481, #2478)

## [1.15.1] - 2022-12-11

* [BUGFIX] Fix domain alias lookup (#2455, #2453)
* [BUGFIX] Fix vim invocation. (#2456, #2424)
* [CLEANUP] Unhide fscopy and fsmove (#2444, #1831)
* [ENHANCEMENT] Add DirName template (#2452)
* [ENHANCEMENT] Add generate.symbols and generate.length (#2443, #2151)
* [ENHANCEMENT] Add template docs (#2445, #1562)
* [ENHANCEMENT] Document supported secret formats. (#2439, #1585)
* [ENHANCEMENT] Pre-populate ID with git values (#2442, #968)
* [ENHANCEMENT] Support german language in the password (#2454, #2451)

## [1.15.0] - 2022-12-03

* [BREAKING] New config format based on git config. (#2395, #1567, #1764, #1819, #1878, #2387, #2418)
* [BUGFIX] Fix symlink deduplication. (#2437, #2402)
* [ENHANCEMENT] Maintain secret structure when parsing (#2433, #2431)
* [ENHANCEMENT] Retain recipients file format (#2432, #2430)

### New config format: gitconfg

Gopass is getting a new config format based on the one use by git itself.
The new implementation is much more flexible and extensible and will allow us
to more easily support new config options going forward. It does also support
a hierachy of configs. That means we can now support system wide defaults
as well as per mount config options.

The system wide configuration gives package maintainers and admins of multi
user deployments the option to pre-set certain options to their liking.

### New default secret format

The default secret format has been rewritten to replace two of the existing
ones (KV and Plain). The new format puts a strong emphasis on retaining the
input as close as possible. And small change that might be visible in some
corner cases is that every secret now contains a terminating new line.

### Recipient files can now contain comments

The parsing of the recipients files (`.gpg-id`) has become more flexible and
can now contain comments. These will be retained when updating these files
through gopass as well.

## [1.14.11] - 2022-11-25

* [BUGFIX] Fix edit on MacOS Ventura (#2426, #2400)
* [BUGFIX] Handle nvi (#2414)
* [BUGFIX] Improve support for non-vim editors (#2427, #2424)
* [BUGFIX] Only pass vim options to vim (#2421, #2412)
* [ENHANCEMENT] Support combined short flags (#2420, #2419)

## [1.14.10] - 2022-11-09

* [BUGFIX] Correctly handle key removal on Windows (#2372, #2371)
* [DOCUMENTATION] (#1878)
* [ENHANCEMENT] Ignore comments in recipient files. (#2394, #2393)
* [ENHANCEMENT] Improve key expiration handling (#2383, #2369)
* [ENHANCEMENT] allow re-encrypting entire directory when (#2373)

## [1.14.9] - 2022-09-28

* [ENHANCEMENT] Make DBus notifications transient (#2364, #2358)

## [1.14.8] - 2022-09-27

* [BUGFIX] Ignore not-existing .ssh dir (#2347, #2333)
* [BUGFIX] Use Wait() to avoid Zombies (#2354, #1666)
* [ENHANCEMENT] Allow modifying default create templates (#2349, #2291)
* [ENHANCEMENT] Improve passage support (#2352, #2059)
* [ENHANCEMENT] Use OS keychain for age passphrase caching (new config option, off by default). (#2351, #2350)

## [1.14.7] - 2022-09-20

* [BUGFIX] Do not ignore symlinks when listing (#2344, #2173)
* [BUGFIX] Do not shadow entries behind folders. (#2341, #2338)
* [BUGFIX] Fix updater on Windows. (#2345, #2011)
* [BUGFIX] Handle Ctrl+C in TOTP (#2342, #2320)
* [ENHANCEMENT] Set vim options instead of sniffing (#2343, #2317)

## [1.14.6] - 2022-09-10

* [BUGFIX] Do not show setup message on version (#2327)
* [BUGFIX] Remove exported public keys of removed (#2328, #2315)
* [ENHANCEMENT] Document extension model. (#2329, #2290)

## [1.14.5] - 2022-09-03

* [BUGFIX] Fix fsck progress bar. Mostly. (#2303)
* [DOCUMENTATION] fix in recommended vim setting (#2318)

## [1.14.4] - 2022-08-02

* [BREAKING] gopass otp will automatically update the counter key in HTOP secrets! (#2278)
* [BUGFIX] Allow removing unknown recipients with --force (#2253)
* [BUGFIX] Honor PASSWORD_STORE_DIR (#2272)
* [BUGFIX] Honor OTP key period from URL (#2278)
* [BUGFIX] Wizard: Enforce min and max length. (#2293)
* [CLEANUP] Use Go 1.19 (#2296)
* [ENHANCEMENT] Automatically sync once a week (#2191)
* [ENHANCEMENT] Scan for vulnerabilities and add SBOM on (#2268)
* [ENHANCEMENT] Use packages.gopass.pw for APT packages (#2261)

## [1.14.3] - 2022-05-31

* [BUGFIX] Do not print progress bar on otp --clip (#2243)
* [BUGFIX] Removing shadowing warning when using -o/--password (#2245)
* [CLEANUP] Deprecate OutputIsRedirected in favour of IsTerminal (#2248)
* [DOCUMENTATION] Adding doc about YAML entries and unsafe-keys (#2244)
* [ENHANCEMENT] Allow deleting multiple secrets (#2239)

## [1.14.2] - 2022-05-22

* [BUGFIX] Fix gpg identity detection (#2218, #2179)
* [BUGFIX] Handle different line breaks in recipient (#2221, #2220)
* [BUGFIX] Stop eating secrets on move (#2211, #2210)
* [ENHANCEMENT] Add flag to keep env variable capitalization (#2226, #2225)
* [ENHANCEMENT] Environment variable GOPASS_PW_DEFAULT_LENGTH can be used to overwrite default password length of 24 characters. (#2219)

## [1.14.1] - 2022-05-02

* [BUGFIX] Do not print missing public key for age. (#2166)
* [BUGFIX] Improve convert output (#2171)
* [BUGFIX] fix errors in zsh completions (#2005)
* [CLEANUP] Migrating to a maintained version of openpgp (#2193)
* [ENHANCEMENT] Avoid decryption on move or copy (#2183, #2181)
* [UX] Upgrade xkcdpwgen to a new version that removes German (#2187)

## [1.14.0] - 2022-03-16

* Add --chars option to print subset of secrets (#2155, #2068)
* [BUGFIX] Always re-encrypt when fsck is invoked with --decrypt. (#2119, #2015)
* [BUGFIX] Body only entries are detected now by show -o (#2109)
* [BUGFIX] Do not hide git error messages (#2118, #1959)
* [BUGFIX] Fix completion when password name contains (#2150)
* [BUGFIX] Fix template func arg order (#2117, #2116)
* [BUGFIX] Fixes an issue where recipients remove may fail (#2147, #1964)
* [BUGFIX] Fixes an issue where recipients remove may fail (#2147, #1964)
* [BUGFIX] Handle from prefix correctly on mv (#2110, #2079)
* [BUGFIX] Handle unencoded secret on cat (#2105)
* [BUGFIX] Make man page consistent with other docs (#2133)
* [BUGFIX] Reject invalid salt with MD5Crypt templates (#2128)
* [BUGFIX] depend *.deb on gnupg instead of dummy (#2050)
* [CLEANUP] Deprecate gopasspw/pinentry (#2095)
* [CLEANUP] Use Go 1.18 (#2156)
* [CLEANUP] Use debug.ReadBuildInfo (#2032)
* [DOCUMENTATION] Fixed link to passwordstore.org (#2129)
* [DOCUMENTATION] document 'gopass cat' (#2051)
* [DOCUMENTATION] improve 'gopass cat' (#2070)
* [DOCUMENTATION] improve 'gopass show -revision -<N>' (#2070)
* [ENHANCEMENT] Add age subcommand (#2103, #2098)
* [ENHANCEMENT] Add gopass audit --expiry (#2067)
* [ENHANCEMENT] Add gopass process (#2066, #1913)
* [ENHANCEMENT] Allow overriding GPG path (#2153)
* [ENHANCEMENT] Automatically export creators key to the (#2159, #1919)
* [ENHANCEMENT] Bump to Go 1.18 (#2058)
* [ENHANCEMENT] Enforce TLSv1.3 (#2085)
* [ENHANCEMENT] Generics (#2034, #2030)
* [ENHANCEMENT] Hide password on MacOS clipboards (#2065)
* [ENHANCEMENT] Passage compat improvements (#2060, #2060)
* [ENHANCEMENT] gopass git invokes git directly (#2102)
* [ENHANCEMENT] Template support for the create wizard (#2064)
* [ENHANCENMENT] Check for MacOS Keychain storing the GPG (#2144)
* [EXPERIMENTAL] Support the Fossil SCM (#2092, #2022)
* [FEATURE] Add env variables for custom clipboard commands. (#2091, #2042)
* [FEATURE] only accept keys with "encryption" key capability (#2047, #1917, #1917)
* [TESTING] Improve two line test ambiguity. (#2091, #2042)
* [TESTING] Use a helper to unset env vars in clipboard tests. (#2091, #2042)
* [UX] OTP code now runs in loop until canceled or used with -o (#2041)

## [1.13.1] - 2022-01-15

* [BUGFIX] Handle from prefix correctly on mv (#2110, #2079)
* [BUGFIX] Handle unencoded secret on cat

## [1.13.0] - 2021-11-13

* [BUGFIX] Do not print OTP progress bar if not in terminal (#2019)
* [BUGFIX] Don't prompt to retype password unnecessarily (#1983)
* [BUGFIX] Fix AutoClip handling on generate (#2024, #2023)
* [BUGFIX] Replace Build Status badge in README (#2016)
* [BUGFIX] The field 'parsing' is now honored with legacy config pre v1.12.7 (#1997)
* [BUGFIX] Use default git branch on setup (#2026, #1945)
* [ENHANCEMENT] Adding a MSI installer for Windows (#2001)
* [ENHANCEMENT] Move password prompts to stderr (#2004)
* [FEATURE] Add capitalized words to memorable passwords (#1985, #1984)
* [UX] Use new progress bar for OTP expiry time (#2019)

## [1.12.8] - 2021-08-28

* [BUGFIX] Use same default for partial config files (#1968)
* [CLEANUP] Remove GOPASS_NOCOLOR in favor of NO_COLOR (#1937, #1936)
* [ENHACNEMENT] Add gopass merge (#1979, #1948)
* [ENHANCEMENT] Add --symbols to gopass pwgen (#1966)
* [ENHANCEMENT] Warn on untracked files (#1972)

## [1.12.7] - 2021-07-02

* DOCUMENTATION Fixed Single Line Formating for Clone Documentation (#1943)
* [BUGFIX] Allow --strict to be chained with --symbols (#1952, #1941)
* [BUGFIX] Normalize recipient IDs before comparison (#1953, #1900)
* [BUGFIX] Use /tmp for GIT_SSH_COMMAND on Mac (#1951, #1896)
* [ENHANCEMENT] Add warning when parsing content (#1950)

## [1.12.6] - 2021-05-01

* [BUGFIX] Do not recurse with a key (#1907, #1906)
* [BUGFIX] Fix SSH control path (#1899, #1896)
* [BUGFIX] Fix gopass env with subtrees (#1894, #1893)
* [BUGFIX] Honor create -s flag (#1891)
* [BUGFIX] Ignore commented values in gpg config (#1901, #1898)
* [ENHANCEMENT] Add better usage instructions (#1912)

## [1.12.5] - 2021-03-27

* [BUGFIX] Allow subkeys (#1843, #1841, #1842)
* [BUGFIX] Avoid logging credentials (#1886, #1883)
* [BUGFIX] Fix SSH Command override on termux (#1881)
* [CLEANUP] Moving pkg/pinentry to gopasspw/pinentry (#1876)
* [ENHANCEMENT] Add -f flag to create (#1867, #1811)
* [ENHANCEMENT] Add gopass ln (#1828)
* [ENHANCEMENT] Add proper diff numbers on sync (#1882)
* [ENHANCEMENT] Update password rules (#1861)

## [1.12.4] - 2021-03-20

* [BUGFIX] Bring back --yes (#1862, #1858)
* [BUGFIX] Fix make install on BSD (#1859)

## [1.12.3] - 2021-03-20

* [BUGFIX] Fix generate -c (#1846, #1844)
* [BUGFIX] Fix gopass update (#1838, #1837)
* [BUGFIX] Fix progress bar on 32 bit archs (#1855, #1854)
* [CLEANUP] Remove the custom formula in favour of the official one. (#1847)
* [ENHANCEMENT] Install manpage when using `make install` (#1845)

## [1.12.2] - 2021-03-13

* [BUGFIX] Do not fail if reminder is unavailable (#1835, #1832)
* [BUGFIX] Do not shadow directories (#1817, #1813)
* [BUGFIX] Do not trigger ClamAV FP (#1810, #1807)
* [BUGFIX] Fix -o (#1822)
* [BUGFIX] Honor Ctrl+C while waiting for user input (#1805, #1800)
* [ENHANCEMENT] Add gopass.1 man page (#1827, #1824)
* [UX] Adding the grep command to --help (#1826, #1825)

## [1.12.1] - 2021-02-17

* [BUGFIX] Enable updater on Windows (#1790, #1789)
* [BUGFIX] Fix progress bar nil pointer access (#1790, #1789)
* [BUGFIX] Fix % char in passwords being treated as formatting (#1794, #1793, #1801)
* [ENHANCEMENT] Add ARCHITECTURE.md (#1787)
* [ENHANCEMENT] Added a env var to disable reminders (#1792)
* [ENHANCEMENT] Remind to run gopass update/fsck/audit after 90d (#1792)

## [1.12.0] - 2021-02-11

WARNING: The self updater does not support updating from 1.11.0 to 1.12.0. Our
release infrastructure does not support the key type used in 1.11.0.

NOTE: This release drops the integrations that were moved to their own repos,
i.e. `git-credential-gopass`, `gopass-hibp`, `gopass-jsonapi` and
`gopass-summon-provider`.

We have implemented proper release signing and verification for the self
updater and brought it back.

* [BUGFIX] Add signature verification for updater (#1717, #1676)
* [BUGFIX] Allow using tilde (#1713, #872)
* [BUGFIX] Always allow removing mounts (#1748, #1746)
* [BUGFIX] Ask passphrase upon key generation (#1715, #1698)
* [BUGFIX] Do not overwrite age keyring (#1734, #1678)
* [BUGFIX] Remove empty parents on gopass rm -r (#1725, #1723)
* [BUGFIX] The empty password must now be confirmed too (#1719)
* [BUGFIX] Use the first GPG found in path on Windows (#1751, #1635)
* [BUGFIX] Warn about --throw-keyids (#1759, #1756)
* [BUGFIX] fixed mixed case keys for key-value, all keys are lower case now (#1778)
* [CLEANUP] Remove migrated binaries (#1712, #1673, #1649, #1652, #1631, #1165, #1711, #1670, #1639)
* [CLEANUP] Remove the ondisk backend (#1720)
* [ENHANCEMENT] Add -A and -B to pwgen (#1716)
* [ENHANCEMENT] Add Pinentry CLI fallback (#1697, #1655)
* [ENHANCEMENT] Add REPL cmd lock (#1744)
* [ENHANCEMENT] Add optional pinentry unescaping (#1621)
* [ENHANCEMENT] Add tpl funcs for Bcrypt and Argon2 (#1706, #1689)
* [ENHANCEMENT] Add windows support to the self updater (#1724, #1722)
* [ENHANCEMENT] Confirm new age keyring passphrases (#1747)
* [ENHANCEMENT] KV secrets are now key-values, supporting multiple same key with different values (#1741)
* [ENHANCEMENT] UTF-8 emojis (#1715, #1698)
* [ENHANCEMENT] Use gpgconf to the the gpg binary (#1758, #1757)
* [ENHANCEMENT] Use main as the git default branch (#1749, #1742)
* [ENHANCEMENT] Use persistent SSH connections (#1755)
* [TESTING] Adding DI to Github Actions (#1728)

## [1.11.0] - 2020-01-12

This is an important bugfix release that should resolve several outstanding
issues and concerns. Since 1.10.0 was released was engaged in a lot of
discussions and realized that compatibility is more important than we first
thought. So we're rolling back some breaking changes and revise some parts of
our roadmap. We will strive to remain compatible with other password store
implementations - but remember this is a goal, not a promise. This means we'll
continue using compatible secrets formats as well as GPG and Git.

* [BUGFIX] Allow secret names to have a colon in the name
* [BUGFIX] Apply limit in list correctly
* [BUGFIX] Correcting newlines handling
* [BUGFIX] Correct missing padding to TOTP entry
* [BUGFIX] Create cache folder if doesn't exist. Relevant
* [BUGFIX] Disable gopass update
* [BUGFIX] Disabling all kind of parsing of the input
* [BUGFIX] Do not duplicate key password in K/V secrets
* [BUGFIX] Do not search for new secrets
* [BUGFIX] fixes gopass-jsonapi for MacTools GPGSuite users.
* [BUGFIX] Fix legacy config parsing
* [BUGFIX] fsck won't correct recipients without --decrypt
* [BUGFIX] Insert is not resetting the pw now if a key:value pair is specified inline
* [BUGFIX] Insert is now parsing its stdin input
* [BUGFIX] Invalidate GPG key list after generation
* [BUGFIX] List no longer uses the store size as its default depth
* [BUGFIX] Nil dereference in cui
* [BUGFIX] Pass arguments to a notification program
* [BUGFIX] Password insert prompt now works on Windows but
* [BUGFIX] Re-adding the global --yes flag
* [BUGFIX] Remove GPG location caching
* [BUGFIX] Restore path-removal from old config-format
* [BUGFIX] Show now correctly handles -C and -u together
* [BUGFIX] The deprecation warning is now output on stderr
* [BUGFIX] Trim version prefix in jsonapi
* [CLEANUP] Remove MIME
* [CLEANUP] Remove the unfinished xc backend
* [CLEANUP] Update to minio/v7
* [DOCUMENTATION] Edited features.md
* [DOCUMENTATION] Improve contributing guide.
* [DOCUMENTATION] Slight updates to reflect the recent code
* [ENHANCEMENT] Adding a trailing separator to the listed folders
* [ENHANCEMENT] Adding the flag show -n to disable output parsing
* [ENHANCEMENT] Adding the option parsing to disable all parsing
* [ENHANCEMENT] fsck now detects leftover Mime secrets
* [ENHANCEMENT] Full windows support
* [ENHANCEMENT] Prompt for edit search result
* [ENHANCEMENT] Re-introduce gopass -c
* [ENHANCEMENT] Show GPG --gen-key error to the user
* [ENHANCEMENT] This is required when using e.g. Gnome Keyring.
* [ENHANCEMENT] Use 32 byte salt by default
* [UX] Preserve content across retries

## [1.10.1] - 2020-08-25

* [BUGFIX] Fix the Makefile
* [BUGFIX] Remove misleading config error message
* [BUGFIX] Re-use existing root store
* [BUGFIX] Use standard Unix directories on MacOS

## [1.10.0] - 2020-08-22

WARNING: This release contains a few breaking changes as well as necessary
packaging changes.

This release is building the foundation for an eventual 2.0 release
which will drop many legacy features and significantly shrink the
codebase to ensure long term maintainability. The goal is to remove
the support for multiple backends and any external dependencies,
including `git` and `gpg` binaries. By default the tool should be easy to use,
secure and modern. We will still support our flagship use cases,
like working in teams. Also gopass might eventually move to an
fully encrypted backend where we don't leak information through
filenames.

Any gopass 1.x release should still be compatible with any
password store implementation (possibly with some caveats).
Beyond that we plan to drop any compatibility goals.

If you are using different Password Store implementations to access your
secrets, e.g. on mobile devices, you might want to run `gopass config mime false`
before performing any kind of write operation on the password store. Otherwise
mutated secrets will be written using the new native gopass MIME format and
might not be readable from other implementations.

This release adds documentation for all supported subcommands in the `docs/commands`
folder and starts define our core use cases in the `docs/usecases` folder.
Please note that the command documentation also serves as a specification on
how these commands are supposed to operate.

Note: We have accumulated too many changes so we've decided to skip the 1.9.3
release and issue the first release of the 1.10. series.

Note to package maintainers: This release adds additional binaries which should
be included in any binary re-distribution of gopass.

* [BREAKING] New secrets format
* [BUGFIX] Allow deleting shadowed secret
* [BUGFIX] Correctly handle exportkeys and auto import for noop
* [BUGFIX] Do not allow malformed secrets
* [BUGFIX] Do not return error on no grep matches
* [BUGFIX] Fix config panic with mounts
* [BUGFIX] Fix fsck progress bar.
* [BUGFIX] Fix git init
* [BUGFIX] Fix optional key passed through find
* [BUGFIX] Fix tree shadowing.
* [BUGFIX] Handle relative path during init
* [BUGFIX] Honor generate --print
* [BUGFIX] Honor trust level during onboarding.
* [BUGFIX] Print RCS error message
* [BUGFIX] Print config parse error to STDERR
* [BUGFIX] Properly initialize crypto during onboarding and
* [BUGFIX] env command: do not crash if called without a command to execute
* [CLEANUP] Merge Storage and RCS backends
* [CLEANUP] Move internal packages to internal
* [CLEANUP] Remove autoclip for gopass show
* [CLEANUP] Remove config option confirm
* [CLEANUP] Remove curses UI
* [CLEANUP] Remove the --sync flag to gopass show
* [CLEANUP] Rename --force to --unsafe for show
* [CLEANUP] Rename xkcd generator options
* [DEPRECATION] Mark gopass git as deprecated
* [DEPRECATION] Remove AutoPrint
* [DEPRECATION] Remove askformore, autosync
* [DEPRECATION] Retire editrecipients option
* [DOCUMENTATION] Document audit, generate, insert and show
* [DOCUMENTATION] Document list flags
* [DOCUMENTATION] Improve documentation of Zsh completion setup
* [ENHANCEMENT] Add GOPASS_DISABLE_MIME to disable new
* [ENHANCEMENT] Add arm and arm64 binaries
* [ENHANCEMENT] Add gopass API (unstable)
* [ENHANCEMENT] Add regexp support to gopass grep
* [ENHANCEMENT] Add zxcvbn password strength checker
* [ENHANCEMENT] Avoid direct show on gopass search
* [ENHANCEMENT] Cache gpg binary location
* [ENHANCEMENT] Ignore binary secrets for audit
* [ENHANCEMENT] Introduce --generator flag
* [ENHANCEMENT] Introduce unsafe-keys
* [ENHANCEMENT] Make audit report passwords not changed
* [ENHANCEMENT] Make show --qr flag complementary
* [ENHANCEMENT] New Debug package
* [ENHANCEMENT] New progress bar
* [ENHANCEMENT] Print password before sync
* [ENHANCEMENT] Provide more helpful config parse errors
* [ENHANCEMENT] Rewrite tree implementation
* [ENHANCEMENT] Show recipients from subfolder id files
* [ENHANCEMENT] Speed up gpg store init
* [ENHANCEMENT] Support changing path with gopass config
* [ENHANCEMENT] Support relative revisions for show
* [ENHANCEMENT] Warn if vim might be leaking secrets
* [ENHANCEMENT] env command: more tests
* [FEATURE] Add Password Rules and Domain Alias support
* [FEATURE] Add experimental backend converter
* [FEATURE] Add remote config for ondisk storage
* [FEATURE] Add remote sync support for the ondisk backend
* [FEATURE] Add summon provider
* [FEATURE] Pinentry API: support OPTION API call
* [FEATURE] REPL
* [TESTING] Add a test to detect shadowing issue with mount

## [1.9.2] - 2020-05-13

* [BUGFIX] Bring back the custom fish completion.
* [BUGFIX] Disable AutoClip when redirecting stdout
* [ENHANCEMENT] Create new sub stores in XDG compliant locations.

## [1.9.1] - 2020-05-09

* [BUGFIX] Do not copy to clipboard with -f
* [BUGFIX] Encrypt parent directory if leaf node exists.
* [BUGFIX] Fix -c and -C for default show action.
* [BUGFIX] Hide git-credential store warning.
* [BUGFIX] Honor notifications setting.
* [BUGFIX] Simplify autoclip behavior
* [DEPRECATION] Remove PASSWORD_STORE_DIR support
* [ENHANCEMENT] Add exportkeys option.
* [ENHANCEMENT] Add memorable password generator
* [ENHANCEMENT] Add preliminary age encryption support.

## [1.9.0] - 2020-05-01

* [ENHANCEMENT] Proper windows support [#1295]
* [ENHANCEMENT] Add pwgen subcommand [#1308]
* [ENHANCEMENT] Only decrypt when needed [#1289]
* [ENHANCEMENT] Full unattended password generation [#1259]
* [ENHANCEMENT] Add -C flag [#1272]
* [ENHANCEMENT] Migrate to urface/cli/v2 [#1276]
* [ENHANCEMENT] Support Termux [#913]
* [BUGFIX] Do not fail if nothing to commit [#1168, #1103]
* [BUGFIX] Restore PASSWORD_STORE_DIR support [#1213]
* [BUGFIX] Do not remove empty second line [#1235]
* [BUGFIX] Do not disable color if no PAGER is available [#1244]
* [BUGFIX] Do not overwrite entry when reading from STDIN [#1245]
* [BUGFIX] Commit when using concurrency gt 1 [#1246]
* [BUGFIX] Do not error out when listing a leaf node [#1300]
* [BUGFIX] Do not overwrite config if PASSWORD_STORE_DIR is set [#1286]
* [BUGFIX] Fix go get support [#1288]
* [DEPRECATION] Remove Dockerfile [#1309]
* [DEPRECATION] Remove Bintray [#1304]
* [DEPRECATION] Deprecate OTP, Binary, YAML git-credentials and xc support [#1301]
* [DEPRECATION] Remove support for OpenPGP (library), GoGit, Vault, Consul and encrypted configs [#1290, #1283, #1282, #1279]

## [1.8.6] - 2019-07-26

* [ENHANCEMENT] Add --password to otp command [#1150]
* [ENHANCEMENT] Support adding key values with colons [#1128]
* [BUGFIX] Allow overwriting directories with --force [#1149]
* [BUGFIX] Sort list of stores when adding recipients [#1144]
* [BUGFIX] Sort recipients by Name not by ID [#1143]
* [BUGFIX] Handle slashes in recipient names [#1139]

## [1.8.5] - 2019-03-03

* [ENHANCEMENT] Improve template handling [#1029]
* [ENHANCEMENT] Remove empty directories [#1009]
* [ENHANCEMENT] Improve performance of unclip [#923]
* [ENHANCEMENT] Add AutoPrint option [#1065]
* [ENHANCEMENT] Follow the rsync convention for cp/mv commands [#1055]
* [BUGFIX] Fix bash completion for MSYS on Windows [#1053]
* [BUGFIX] Git clone failing [#1036]

## [1.8.4] - 2018-12-26

* [ENHANCEMENT] Evaluate templates when inserting single secrets [#1023]
* [ENHANCEMENT] Add fuzzy search dialog for gopass otp [#1021]
* [ENHANCEMENT] Add edit option to search dialog [#1019]
* [ENHANCEMENT] Introduce build tags for experimental features [#1000]
* [BUGFIX] Fix recursive delete [#1024]
* [BUGFIX] Abort tests on critical failures [#997]
* [BUGFIX] Zsh autocompletion [#996]

## [1.8.3] - 2018-11-19

* [ENHANCEMENT] Add zsh autocompletion for insert and generate [#988]
* [ENHANCEMENT] Set exit code for filtered ls without result [#983]
* [ENHANCEMENT] Improve generate command [#948]
* [ENHANCEMENT] Print summary for grep [#943]
* [ENHANCEMENT] Documentation updates [#924, #890, #918, #919, #920, #944, #952, #958, #969, #985]
* [ENHANCEMENT] jsonapi: Add windows support for configure [#904]
* [ENHANCEMENT] jsonapi: Add getVersion [#893]
* [ENHANCEMENT] Support symlinks for fs storage backend [#886]
* [BUGFIX] Offer store selection with exactly one mount point as well [#987]
* [BUGFIX] Edit entry selected by fuzzy search [#979]
* [BUGFIX] Fix path handling on windows [#970]
* [BUGFIX] Remove quotes [#967]
* [BUGFIX] Properly handle git add for removed files [#946]
* [BUGFIX] HAndle already mounted and not initialized errors [#945]
* [BUGFIX] Fix HIBP command options [#936]
* [BUGFIX] Offer secret selection on edit command [#929]
* [BUGFIX] jsonapi: add initialize [#903]
* [BUGFIX] Update external dependencies [#884, #932, #981]
* [BUGFIX] Use valid crypto backend for key selection [#889]

## [1.8.2] - 2018-06-28

* [ENHANCEMENT] Improve fsck output [#859]
* [ENHANCEMENT] Enable notifications on FreeBSD [#863]
* [ENHANCEMENT] Redirect errors to stderr [#880]
* [ENHANCEMENT] Do not writer version to config [#883]
* [BUGFIX] Fix commit on move [#860]
* [BUGFIX] Properly check store initialization [#865]

## [1.8.1] - 2018-06-08

* [BUGFIX] Trim fsck path [#856]
* [BUGFIX] Handle URL parse errors in create [#855]

## [1.8.0] - 2018-06-06

This release includes several possibly breaking changes.
The `gopass move` implementation was refactored to properly support moving
entries and subtrees across mount points. This may change the behaviour slightly.
Also the build flags were changed to build PIE binaries. This should not affect
the runtime behaviour, but we could not test this on all platforms, yet.

* [BREAKING] Make move work recursively and across stores [#821]
* [FEATURE] Add git credential caching [#743]
* [FEATURE] Add local recipient integrity checks [#800 #826]
* [ENHANCEMENT] Handle key-value pairs on generate and insert [#790]
* [ENHANCEMENT] Add gpg.listKeys caching [#804]
* [ENHANCEMENT] Add append mode for gopass insert [#807]
* [ENHANCEMENT] Support external password generators [#811]
* [ENHANCEMENT] Add gopass generate completion heuristic [#817]
* [ENHANCEMENT] Add revive linter checks [#822]
* [ENHANCEMENT] Remove -static build flag, enable CGO and -buildmode=PIE [#823]
* [ENHANCEMENT] Warn if RCS backend is noop during gopass sync [#825]
* [ENHANCEMENT] Support for special password rules on generate [#832]
* [ENHANCEMENT] Improve create wizard [#842]
* [ENHANCEMENT] Honor templates on generate [#847]
* [ENHANCEMENT] Support NO_COLOR [#851]
* [BUGFIX] Reset clipboard timer on repeated copy [#813]
* [BUGFIX] Add --force to git add invocation [#839]
* [BUGFIX] Rename updater GitHub Organisation [#818]
* [BUGFIX] Default to origin master for git pull [#819]
* [BUGFIX] Properly propagate RCS backend on gopass clone [#820]
* [BUGFIX] Fix sub store config propagation [#837 #841]
* [BUGFIX] Use default for password store dir [#846]
* [BUGFIX] Properly handle autosync on recipients save [#848]
* [BUGFIX] Resolve key IDs to fingerprints before adding or removing [#850]

## [1.7.2] - 2018-05-28

* [BUGFIX] Fix tilde expansion [#802]

## [1.7.1] - 2018-05-25

* [BUGFIX] Add nogit compat handler [#792]
* [BUGFIX] Fix reencrypt [#796]

## [1.7.0] - 2018-05-22

* [FEATURE] Pluggable crypto, storage and RCS backends. Including a pure-Go NaCl based crypto backend [#645] [#680] [#736] [#777]
* [FEATURE] Password history [#660]
* [FEATURE] Vault backend [#723] [#730]
* [FEATURE] Consul backend [#697]
* [FEATURE] HIBPv2 Dump and API support [#666] [#706]
* [FEATURE] Select recipients per secret [#703]
* [FEATURE] Add experimental OpenPGP crypto backend [#670]
* [ENHANCEMENT] Support HIBPv2 API and Dumps [#666]
* [ENHANCEMENT] Robust K/V parser with YAML fallback [#659]
* [ENHANCEMENT] Restrict fsck to given path [#721]
* [ENHANCEMENT] Refactor [#702] [#708] [#715] [#722] [#731]
* [ENHANCEMENT] Proper Makefile dependencies [#707]
* [ENHANCEMENT] Auto-copy with safecontent [#685]
* [ENHANCEMENT] Add disable notifications option [#690]
* [ENHANCEMENT] Migrate from govendor to dep [#688]
* [ENHANCEMENT] Improve test coverage [#732] [#781] [#782]
* [ENHANCEMENT] Improvate YAML handling [#739]
* [ENHANCEMENT] Audit freshly generated passwords [#761]
* [BUGFIX] Use sh instead of bash [#699]
* [BUGFIX] Lookup correct remote for current branch [#692]
* [BUGFIX] Fix GPG binary detection on Windows [#681] [#693]
* [BUGFIX] Version [#727]
* [BUGFIX] Git init [#729]
* [BUGFIX] Secret.String() [#738]
* [BUGFIX] Fix generate --symbols [#742] [#783]

## [1.6.11] - 2018-02-20

* [ENHANCEMENT] Documentation updates [#648] [#656]
* [ENHANCEMENT] Add secret completions to edit command in zsh [#654]
* [BUGFIX] Avoid escaping values added to secrets [#658]
* [BUGFIX] Fix parsing of GPG UIDs [#650]

## [1.6.10] - 2018-01-18

* [ENHANCEMENT] Add Travis MacOS builds [#618]
* [ENHANCEMENT] Make gopass build on DragonFlyBSD [#619]
* [ENHANCEMENT] Increase test coverage [#621] [#622] [#624]
* [BUGFIX] Properly handle sub-store configuration [#625]
* [BUGFIX] Fix Makefile [#615] [#617]
* [BUGFIX] Fix failing tests on MacOS [#614]

## [1.6.9] - 2018-01-05

* [BUGFIX] Fix update URL check [#610]

## [1.6.8] - 2018-01-05

* [ENHANCEMENT] Add OpenBSD Ksh completion [#586]
* [ENHANCEMENT] Increase test coverage [#589] [#590] [#592] [#595] [#596] [#597] [#601] [#602] [#603] [#604]
* [ENHANCEMENT] Update Documentation and Dockerfile [#591] [#605]
* [BUGFIX] Use Termwiz CUI on OpenBSD [#588]
* [BUGFIX] Fix create wizard [#594]
* [BUGFIX] Use persistent bufio.Reader [#607]

## [1.6.7] - 2017-12-31

* [ENHANCEMENT] Add --sync flag to gopass show [#544]
* [ENHANCEMENT] Update dependencies [#547]
* [ENHANCEMENT] Use gocui for terminal UI [#562]
* [ENHANCEMENT] Increase test coverage [#548] [#549] [#567] [#568] [#570] [#572] [#574] [#575] [#577] [#578] [#583] [#584]
* [ENHANCEMENT] Add Dockerfile [#561]
* [ENHANCEMENT] Add zsh and fish completion generator [#565]
* [ENHANCEMENT] Add go-fuzz instrumentation [#576]
* [BUGFIX] Catch URL parse errors [#546]

## [1.6.6] - 2017-12-20

* [FEATURE] Selective Sync [#538]
* [ENHANCEMENT] Make termwiz honor copy flag [#534]
* [ENHANCEMENT] Make shell completion respect binary name [#536]
* [ENHANCEMENT] Refactor [#533] [#540] [#541] [#542]
* [BUGFIX] Show git output [#529]

## [1.6.5] - 2017-12-15

* [ENHANCEMENT] Handle errors gracefully [#524]
* [BUGFIX] Follow symlinks [#519]
* [BUGFIX] Improve GPG binary detection [#520] [#522]

## [1.6.4] - 2017-12-13

* [ENHANCEMENT] Support desktop notifications on Mac and Windows [#513]
* [BUGFIX] Fix slice out of bounds error [#517]
* [BUGFIX] Allow .password-store to be a symlink [#516]
* [BUGFIX] Respect --store flag to git sub command [#512]

## [1.6.3] - 2017-12-12

* [ENHANCEMENT] Avoid altering YAML secrets unless necessary [#508]
* [ENHANCEMENT] Documentation updates [#493] [#509]
* [ENHANCEMENT] Abort if no GPG binary was found [#506]
* [ENHANCEMENT] Support GOPASS_GPG_OPTS and GOPASS_UMASK [#504]
* [BUGFIX] Create .gpg-keys if it does not exist [#507]

## [1.6.2] - 2017-12-02

* [FEATURE] Add gopass fix command [#471]
* [ENHANCEMENT] Add pledge support on OpenBSD [#469]
* [ENHANCEMENT] Improve no clipboard warning [#484]
* [BUGFIX] Allow OTP entry in password field [#467]
* [BUGFIX] Default to vi if no other editor is available [#479]
* [BUGFIX] Avoid auto-search running non-interactively [#483]

## [1.6.1] - 2017-11-15

* [FEATURE] Add generic OTP action [#440]
* [ENHANCEMENT] Ignore any secret that does not end with .gpg [#461]
* [ENHANCEMENT] Add option to display only the password [#455]
* [ENHANCEMENT] Disable fuzzy search for gopass find [#454]
* [BUGFIX] Fix .gpg-id selection for sub folders [#465]
* [BUGFIX] Set gpg.program if possible [#464]
* [BUGFIX] Allow access to secrets shadowed by a folder [#463]
* [BUGFIX] Set GPG_TTY [#452]
* [BUGFIX] Fix termbox UI on OpenBSD [#446]
* [BUGFIX] Fix tests and paths on Windows [#421] [#431] [#442] [#450]

## [1.6.0] - 2017-11-03

* [FEATURE] Add Desktop notifications (Linux/DBus only) [#434] [#435]
* [ENHANCEMENT] Show public key identities before importing [#427]
* [ENHANCEMENT] Initialize local git config on gopass clone [#429]
* [ENHANCEMENT] Do not print generated passwords by default [#430]
* [ENHANCEMENT] Clear KDE Klipper History on clipboard clearing [#434]
* [ENHANCEMENT] Refactor git backend [#437]
* [BUGFIX] Fix recipients remove when using email as identifier [#436]

## [1.5.1] - 2017-10-25

* [ENHANCEMENT] Re-introduce usecolor config option [#414]
* [ENHANCEMENT] Improve documentation [#407] [#409] [#416] [#417]
* [ENHANCEMENT] Add language switch for xckd-style generation [#406]
* [BUGFIX] Fix GPG binary detection [#419]
* [BUGFIX] Fix tests on windows [#421]

## [1.5.0] - 2017-10-17

* [FEATURE] Add secret creation wizard [#386]
* [FEATURE] Add onboarding wizard [#387]
* [FEATURE] Wizard for recipients add/remove [#359]
* [FEATURE] XKCD#936 inspired password generation [#368]
* [FEATURE] Add update wizard [#395]
* [ENHANCEMENT] Overhaul documentation [#383] [#384]
* [ENHANCEMENT] Attempt to get TOTP key from YAML [#376]
* [ENHANCEMENT] Allow find to take -c [#378]
* [ENHANCEMENT] Improve terminal wizard [#385]
* [ENHANCEMENT] Improve responsiveness by context usage [#388]
* [ENHANCEMENT] Improve output readability [#392] [#393]
* [ENHANCEMENT] Automatic GPG key generation [#391]
* [BUGFIX] Relax YAML document marker handling [#398]

## [1.4.1] - 2017-10-05

* [BUGFIX] Support pre-1.3.0 configs [#382]
* [BUGFIX] Turn YAML errors into warnings [#380]

## [1.4.0] - 2017-10-04

* [FEATURE] Add fuzzy search [#317]
* [FEATURE] Allow restricting charset of generated passwords [#270]
* [FEATURE] Check quality of newly inserted passwords with crunchy [#276]
* [FEATURE] JSON API [#326]
* [FEATURE] Per-Mount configuration options [#330]
* [FEATURE] Terminal selection of results [#259]
* [FEATURE] gopass sync [#303]
* [ENHANCEMENT] Build with Go 1.9 [#294]
* [ENHANCEMENT] Display single find result directly [#265]
* [ENHANCEMENT] Global --yes flag [#327]
* [ENHANCEMENT] Improve error handling and propagation [#280]
* [ENHANCEMENT] Omit newline when not writing to a terminal [#325]
* [ENHANCEMENT] Only commit once per recipient batch operation [#329]
* [ENHANCEMENT] Provide partial support for .gpg-id files in sub folders [#291]
* [ENHANCEMENT] Trim any trailing newlines or carriage returns in show output [#296]
* [ENHANCEMENT] Use contexts [#310]
* [ENHANCEMENT] Use contexts to cancel long running operations [#358]
* [ENHANCEMENT] Use default editors [#286]
* [ENHANCEMENT] Improve documentation [#365]
* [ENHANCEMENT] Print selected entry [#372]
* [BUGFIX] Confirm removal of directories [#309]
* [BUGFIX] Only confirm recipients once during batch operations [#328]
* [BUGFIX] Only overwrite password on insert [#323]
* [BUGFIX] Avoid Show/Find recursion [#360]
* [BUGFIX] Remove deprecated special case for .yaml files [#362]
* [BUGFIX] Do not offer invalid keys [#364]
* [BUGFIX] Assign path only if resolving symlink succeeds [#370]

## [1.3.2] - 2017-08-22

* [BUGFIX] Fix git version output [#274]

## [1.3.1] - 2017-08-15

* [BUGFIX] Enable AutoSync by default [#267]
* [BUGFIX] git - do not abort if a store has no remote [#261]
* [BUGFIX] Fix IFS in bash completion [#268]

## [1.3.0] - 2017-08-11

* [BREAKING] Enforce YAML document markers [#193]
* [BREAKING] Simplify configuration [#213]
* [BREAKING] Align gopass init flags with other commands [#252]
* [FEATURE] Implement pager feature [#163]
* [FEATURE] Add basic fish completion [#168]
* [FEATURE] Add version check [#205]
* [FEATURE] Add gopass audit command [#228]
* [FEATURE] Add gopass audit hibp command [#239]
* [ENHANCEMENT] Disable auto-push while re-encrypting [#171]
* [ENHANCEMENT] Configure git user and email before initial git commit [#185]
* [ENHANCEMENT] Add recursive git operations [#186]
* [ENHANCEMENT] Document missing config options [#188]
* [ENHANCEMENT] Only check and load missing GPG keys after git pull [#190]
* [ENHANCEMENT] Only encrypt for valid recipients [#191]
* [ENHANCEMENT] Check and import missing GPG keys on recipients show [#204]
* [ENHANCEMENT] Save recipients on show [#207]
* [ENHANCEMENT] Include GPG and Git version in gopass version output [#210]
* [ENHANCEMENT] Support more flexible YAML documents [#217]
* [ENHANCEMENT] Simplify mounts add by inferring local path [#219]
* [ENHANCEMENT] Add contributor documentation [#222]
* [ENHANCEMENT] Re-use selected encryption key for git signing [#247]
* [ENHANCEMENT] Setup git push.default [#248]
* [BUGFIX] Fix nil-pointer check on non existing sub tree [#183]
* [BUGFIX] Fix load-keys [#203]
* [BUGFIX] Only match mounts on folders [#240]
* [BUGFIX] Disable checkRecipients as it conflicts with alwaysTrust [#242]

## [1.2.0] - 2017-06-21

* [FEATURE] YAML support [#125]
* [FEATURE] Binary support [#136]
* [ENHANCEMENT] Increase test coverage [#160]
* [ENHANCEMENT] Use secure temporary storage on MacOS [#144]
* [ENHANCEMENT] Use goreleaser [#151]
* [BUGFIX] Fix git invocation [#140]
* [BUGFIX] Fix missing recipients on init [#141]
* [BUGFIX] Fix sorting of mount points [#148]

## [1.1.2] - 2017-06-14

* [BUGFIX] Fix gopass init --store [#129]
* [BUGFIX] Fix gopass init [#127]

## [1.1.1] - 2017-06-13

* [ENHANCEMENT] Allow files and folders with the same name [#124]
* [ENHANCEMENT] Improve error messages [#121]
* [ENHANCEMENT] Add rm aliases to remove commands [#119]
* [BUGFIX] Several bug fixes for multi-repository handling [#123]

## [1.1.0] - 2017-05-31

* [FEATURE] Support templates [#1]
* [FEATURE] QR Code output [#64]
* [ENHANCEMENT] If entry was not found start search [#109]
* [ENHANCEMENT] Do not write color codes unless terminal [#111]
* [ENHANCEMENT] Make find compare case insensitive [#108]
* [ENHANCEMENT] Enforce UNIX style line endings [#105]
* [ENHANCEMENT] Use XDG_CONFIG_HOME [#67]
* [ENHANCEMENT] Support symlinks [#41]
* [ENHANCEMENT] Add nocolor config flag [#33]
* [ENHANCEMENT] Accept args for editor [#30]
* [BUGFIX] Build fixes for Windows [#14]

## [1.0.2] - 2017-03-24

* [ENHANCEMENT] Improve mounts and init commands [#87]
* [ENHANCEMENT] Document behavior of `-c` [#82]
* [ENHANCEMENT] Pass custom arguments to dmenu completion [#72]
* [ENHANCEMENT] Build with Go 1.8 [#65]
* [BUGFIX] Improve recursive deletes [#55]
* [BUGFIX] Bypass prompts on gopass insert --force [#66]
* [BUGFIX] Able to store secrets, but with errors [#13]
* [BUGFIX] Don't prompt if input from stdin [#58]
* [BUGFIX] Git add fails to "add" removed files [#57]

## [1.0.1] - 2017-02-13

* [FEATURE] Add dmenu support [#47]
* [ENHANCEMENT] Extend GOPASS_DEBUG coverage [#31]
* [ENHANCEMENT] Accept args for editor [#30]
* [ENHANCEMENT] Use gpg2 if available [#9]
* [BUGFIX] Fix git error handling in saveRecipients [#32]
* [BUGFIX] Check if ExpirationDate is set [#28]
* [BUGFIX] Change user.signkey to user.signingkey [#26]
* [BUGFIX] Only copy the first line to the clipboard [#21]
* [BUGFIX] Add search alias to find [#8]

## [1.0.0] - 2017-02-02

* [ENHANCEMENT] Support mounted sub-stores
* [ENHANCEMENT] git auto-push and auto-pull
* [ENHANCEMENT] git-style config editing
* [ENHANCEMENT] Simplified recipient management
* [ENHANCEMENT] Interactive questions for missing parameters

[Unreleased]: https://github.com/gopasspw/gopass/compare/v1.18.3...HEAD
[1.18.3]: https://github.com/gopasspw/gopass/compare/v1.18.2...v1.18.3
[1.18.2]: https://github.com/gopasspw/gopass/compare/v1.18.1...v1.18.2
[1.18.1]: https://github.com/gopasspw/gopass/compare/v1.18.0...v1.18.1
[1.18.0]: https://github.com/gopasspw/gopass/compare/v1.17.8...v1.18.0
[1.18.0-rc.1]: https://github.com/gopasspw/gopass/compare/v1.17.8...v1.18.0-rc.1
[1.17.8]: https://github.com/gopasspw/gopass/compare/v1.17.7...v1.17.8
[1.17.7]: https://github.com/gopasspw/gopass/compare/v1.17.6...v1.17.7
[1.17.6]: https://github.com/gopasspw/gopass/compare/v1.17.5...v1.17.6
[1.17.5]: https://github.com/gopasspw/gopass/compare/v1.17.4...v1.17.5
[1.17.4]: https://github.com/gopasspw/gopass/compare/v1.17.3...v1.17.4
[1.17.3]: https://github.com/gopasspw/gopass/compare/v1.17.2...v1.17.3
[1.17.2]: https://github.com/gopasspw/gopass/compare/v1.17.1...v1.17.2
[1.17.1]: https://github.com/gopasspw/gopass/compare/v1.17.0...v1.17.1
[1.17.0]: https://github.com/gopasspw/gopass/compare/v1.16.1...v1.17.0
[1.16.1]: https://github.com/gopasspw/gopass/compare/v1.16.0...v1.16.1
[1.16.0]: https://github.com/gopasspw/gopass/compare/v1.15.18...v1.16.0
[1.15.18]: https://github.com/gopasspw/gopass/compare/v1.15.17...v1.15.18
[1.15.17]: https://github.com/gopasspw/gopass/compare/v1.15.16...v1.15.17
[1.15.16]: https://github.com/gopasspw/gopass/compare/v1.15.15...v1.15.16
[1.15.15]: https://github.com/gopasspw/gopass/compare/v1.15.14...v1.15.15
[1.15.14]: https://github.com/gopasspw/gopass/compare/v1.15.13...v1.15.14
[1.15.13]: https://github.com/gopasspw/gopass/compare/v1.15.12...v1.15.13
[1.15.12]: https://github.com/gopasspw/gopass/compare/v1.15.11...v1.15.12
[1.15.11]: https://github.com/gopasspw/gopass/compare/v1.15.10...v1.15.11
[1.15.10]: https://github.com/gopasspw/gopass/compare/v1.15.9...v1.15.10
[1.15.9]: https://github.com/gopasspw/gopass/compare/v1.15.8...v1.15.9
[1.15.8]: https://github.com/gopasspw/gopass/compare/v1.15.7...v1.15.8
[1.15.7]: https://github.com/gopasspw/gopass/compare/v1.15.6...v1.15.7
[1.15.6]: https://github.com/gopasspw/gopass/compare/v1.15.5...v1.15.6
[1.15.5]: https://github.com/gopasspw/gopass/compare/v1.15.4...v1.15.5
[1.15.4]: https://github.com/gopasspw/gopass/compare/v1.15.3...v1.15.4
[1.15.3]: https://github.com/gopasspw/gopass/compare/v1.15.2...v1.15.3
[1.15.2]: https://github.com/gopasspw/gopass/compare/v1.15.1...v1.15.2
[1.15.1]: https://github.com/gopasspw/gopass/compare/v1.15.0...v1.15.1
[1.15.0]: https://github.com/gopasspw/gopass/compare/v1.14.11...v1.15.0
[1.14.11]: https://github.com/gopasspw/gopass/compare/v1.14.10...v1.14.11
[1.14.10]: https://github.com/gopasspw/gopass/compare/v1.14.9...v1.14.10
[1.14.9]: https://github.com/gopasspw/gopass/compare/v1.14.8...v1.14.9
[1.14.8]: https://github.com/gopasspw/gopass/compare/v1.14.7...v1.14.8
[1.14.7]: https://github.com/gopasspw/gopass/compare/v1.14.6...v1.14.7
[1.14.6]: https://github.com/gopasspw/gopass/compare/v1.14.5...v1.14.6
[1.14.5]: https://github.com/gopasspw/gopass/compare/v1.14.4...v1.14.5
[1.14.4]: https://github.com/gopasspw/gopass/compare/v1.14.3...v1.14.4
[1.14.3]: https://github.com/gopasspw/gopass/compare/v1.14.2...v1.14.3
[1.14.2]: https://github.com/gopasspw/gopass/compare/v1.14.1...v1.14.2
[1.14.1]: https://github.com/gopasspw/gopass/compare/v1.14.0...v1.14.1
[1.14.0]: https://github.com/gopasspw/gopass/compare/v1.13.1...v1.14.0
[1.13.1]: https://github.com/gopasspw/gopass/compare/v1.13.0...v1.13.1
[1.13.0]: https://github.com/gopasspw/gopass/compare/v1.12.8...v1.13.0
[1.12.8]: https://github.com/gopasspw/gopass/compare/v1.12.7...v1.12.8
[1.12.7]: https://github.com/gopasspw/gopass/compare/v1.12.6...v1.12.7
[1.12.6]: https://github.com/gopasspw/gopass/compare/v1.12.5...v1.12.6
[1.12.5]: https://github.com/gopasspw/gopass/compare/v1.12.4...v1.12.5
[1.12.4]: https://github.com/gopasspw/gopass/compare/v1.12.3...v1.12.4
[1.12.3]: https://github.com/gopasspw/gopass/compare/v1.12.2...v1.12.3
[1.12.2]: https://github.com/gopasspw/gopass/compare/v1.12.1...v1.12.2
[1.12.1]: https://github.com/gopasspw/gopass/compare/v1.12.0...v1.12.1
[1.12.0]: https://github.com/gopasspw/gopass/compare/v1.11.0...v1.12.0
[1.11.0]: https://github.com/gopasspw/gopass/compare/v1.10.1...v1.11.0
[1.10.1]: https://github.com/gopasspw/gopass/compare/v1.10.0...v1.10.1
[1.10.0]: https://github.com/gopasspw/gopass/compare/v1.9.2...v1.10.0
[1.9.2]: https://github.com/gopasspw/gopass/compare/v1.9.1...v1.9.2
[1.9.1]: https://github.com/gopasspw/gopass/compare/v1.9.0...v1.9.1
[1.9.0]: https://github.com/gopasspw/gopass/compare/v1.8.6...v1.9.0
[1.8.6]: https://github.com/gopasspw/gopass/compare/v1.8.5...v1.8.6
[1.8.5]: https://github.com/gopasspw/gopass/compare/v1.8.4...v1.8.5
[1.8.4]: https://github.com/gopasspw/gopass/compare/v1.8.3...v1.8.4
[1.8.3]: https://github.com/gopasspw/gopass/compare/v1.8.2...v1.8.3
[1.8.2]: https://github.com/gopasspw/gopass/compare/v1.8.1...v1.8.2
[1.8.1]: https://github.com/gopasspw/gopass/compare/v1.8.0...v1.8.1
[1.8.0]: https://github.com/gopasspw/gopass/compare/v1.7.2...v1.8.0
[1.7.2]: https://github.com/gopasspw/gopass/compare/v1.7.1...v1.7.2
[1.7.1]: https://github.com/gopasspw/gopass/compare/v1.7.0...v1.7.1
[1.7.0]: https://github.com/gopasspw/gopass/compare/v1.6.11...v1.7.0
[1.6.11]: https://github.com/gopasspw/gopass/compare/v1.6.10...v1.6.11
[1.6.10]: https://github.com/gopasspw/gopass/compare/v1.6.9...v1.6.10
[1.6.9]: https://github.com/gopasspw/gopass/compare/v1.6.8...v1.6.9
[1.6.8]: https://github.com/gopasspw/gopass/compare/v1.6.7...v1.6.8
[1.6.7]: https://github.com/gopasspw/gopass/compare/v1.6.6...v1.6.7
[1.6.6]: https://github.com/gopasspw/gopass/compare/v1.6.5...v1.6.6
[1.6.5]: https://github.com/gopasspw/gopass/compare/v1.6.4...v1.6.5
[1.6.4]: https://github.com/gopasspw/gopass/compare/v1.6.3...v1.6.4
[1.6.3]: https://github.com/gopasspw/gopass/compare/v1.6.2...v1.6.3
[1.6.2]: https://github.com/gopasspw/gopass/compare/v1.6.1...v1.6.2
[1.6.1]: https://github.com/gopasspw/gopass/compare/v1.6.0...v1.6.1
[1.6.0]: https://github.com/gopasspw/gopass/compare/v1.5.1...v1.6.0
[1.5.1]: https://github.com/gopasspw/gopass/compare/v1.5.0...v1.5.1
[1.5.0]: https://github.com/gopasspw/gopass/compare/v1.4.1...v1.5.0
[1.4.1]: https://github.com/gopasspw/gopass/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/gopasspw/gopass/compare/v1.3.2...v1.4.0
[1.3.2]: https://github.com/gopasspw/gopass/compare/v1.3.1...v1.3.2
[1.3.1]: https://github.com/gopasspw/gopass/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/gopasspw/gopass/compare/v1.2.0...v1.3.0
[1.2.0]: https://github.com/gopasspw/gopass/compare/v1.1.2...v1.2.0
[1.1.2]: https://github.com/gopasspw/gopass/compare/v1.1.1...v1.1.2
[1.1.1]: https://github.com/gopasspw/gopass/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/gopasspw/gopass/compare/v1.0.2...v1.1.0
[1.0.2]: https://github.com/gopasspw/gopass/compare/v1.0.1...v1.0.2
[1.0.1]: https://github.com/gopasspw/gopass/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/gopasspw/gopass/releases/tag/v1.0.0
