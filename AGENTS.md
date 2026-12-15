# Project Overview

gopass is a command line application that allows users to managed their passwords and other secrets inside encrypted files. Those files are usually encrypted using gpg (but other backends like age do exist). The files are usually managed using git (but other VCS backends exist as well). The CLI is primarily intended for human users.

Several integration exist, these are stand alone projects that use the exposed gopass API to interact with an existing password store.

gopass supports multiple password stores. It requires at least one root store but any number of additional stores can be mounted, just like filesystems on Linux, inside the root store. Each store can use a different encryption method and VCS.

The primary use case of using different password stores is to encrypt and share the content with a different set of recipients.

The project is specifically targeting users on all major platform, i.e. Linux, Unix, MacOS and Windows.

## Folder Structure

- `/docs`: Contains human readable documentation for the project.
- `/helpers`: Contains tools used to maintain the project. Users usually don't use those, these are mainly for developers and maintainers of the project. Do not touch this directory unless instructed to do so.
- `/internal`: Contains most of the implementation of the project. It is visibility restricted so other projects can not depend on it and we can be very liberal with breaking changes.
- `/pkg`: Contains the public API (inside `/pkg/gopass`) used by our integrations and other projects as well as necessary support packages to make using the API feasible.
- `/tests`: Contains only integration tests, i.e. those mock a real GPG-based gopass installation. They are quite slow but provide kind of a regression testing. Remember to add or adjust those when adding major new features.
- `/internal/action`: Contains the different CLI subcommands. Usually one file per top-level subcommand (e.g. the implementation for `gopass ls` is in `/internal/action/list.go`) with an accompanying `_test.go` file that contains the unit tests. All commands need to be registered in `/internal/action/commands.go`.
- `/internal/audit`: Contains the audit code that checks password stores for weak passwords or related issues.
- `/internal/backend`: Contains the different backend implementations for both encryption as well as version controlled storage. Storage implementations need to register themselves in `/internal/backend.StorageRegistry` while encryption backends need to register in `/internal/backend.CryptoRegistry`.
- `/internal/backend/crypto/age`: Contains the `age` encryption backend. It is a pure-Go implementation. Refer to the [docs](docs/backends/age.md) as well.
- `/internal/backend/crypto/gpg/cli`: Contains the `gpg` encryption backend. It mostly uses the `gpg` binary to support the different configurations (e.g. smart cards) which wouldn't be possible with existing pure-Go implementation. Refer to [docs](docs/backends/gpg.md) as well.
- `/internal/backend/crypto/plain`: Contains the plaintext backend (no encryption). This should only be used for testing. Users should never use this.
- `/internal/backend/storage/fossilfs`: Contains an experimental storage backend using the Fossil SCM. It might be removed in the future.
- `/internal/backend/storage/fs`: Contains a storage backend without SCM integration, i.e. it simply writes to files on disk without versioning support. Should usually only be used for tests or if users have some kind of transparent versioning system underneath.
- `/internal/backend/storage/gitfs`: Contains the primary storage backend that is using `git` to manage files.
- `/internal/config`: Contains our custom config handling. It is based on the git configuration file format as implemented by our [gitconfig](http://github.com/gopasspw/gitconfig) package (`NoLocalIncludes = true`). Prefer user-scoped helpers (`config.UserBool`, `config.UserString`, `config.UserInt`, `config.UserStrings`) for security-sensitive settings, and monotonic helpers (`config.UserOrStoreBool`, `config.UserOrStoreInt`) for allowlisted protective settings that a per-store config may only tighten. Use `config.Bool`/`String`/`Int` only when per-store config lookup is explicitly intended and allowlisted. Avoid touching the `legacy` package underneath unless asked to.
- `/internal/out`: Contains our output helpers. Prefer those over Go standard lib packages (like fmt) for consistency. Use `out.Untrusted`, `out.UntrustedText`, and `out.Truncated` when printing untrusted store/external strings to a terminal, `out.Secret` for secret values, `out.ToStderr` for diagnostic output, and `out.WithWriter` in tests instead of mutating package globals.
- `/internal/store`: Contains the core of the password store implementation (utilizing the configured backends) and `store.ValidateSecretName` for secret path validation.
- `/internal/store/root`: Contains the root store. This always exist once in a gopass process. It delegates most operations to one or more leaf stores.
- `/internal/store/leaf`: Contains the leaf store. There must be at least one initialized leaf store per gopass instance. But there can be as many as necessary.
- `/pkg/appdir`: Contains a facility for providing system-dependentt paths for application resources, like config or cache directories. It does honor the `GOPASS_HOMEDIR` variable. This is very useful for testing since a gopass instance running with this variable set to a temporary location will not interfere with the actual production instance a user might be using.
- `/pkg/clipboard`: Contains methods to interact with clipboards on all major operating systems. It is using our [clipboard](http://github.com/gopasspw/clipboard) package. It also supports clearing the clipboard after a given interval.
- `/pkg/ctxutil`: Provides the necessary plumbling to interact with config values stored in the context. Avoid adding new context keys if possible and prefer config values. But if adding context keys is necessary they should only be defined in this file.
- `/pkg/debug`: Contains a debug package with different verbosity levels. Use it to output debug information to a debug log. Never log secret values unless gated on `debug.IsLogSecretsEnabled()`; implement `SafeStr() string` on types holding secret material.
- `/pkg/fsutil`: Contains various helpers for interacting with the filesystem (including `fsutil.WritePrivateFile` and symlink-safe file helpers). Prefer those over implementing these checks from scratch.
- `/pkg/gopass`: Contains the public gopass API to interact with existing password stores. The `api` sub package contains the actual API and the `secrets` sub package the different secret types we support.
- `/pkg/otp`: Contains functions to handle OTP secrets. It parses OTP secrets from various formats and generates QR codes for them.
- `/pkg/passkey`: Implements support for WebAuthn credentials for authentication.
- `/pkg/pinentry/cli`: Contains a pinentry client that uses the terminal for input and output. It is a drop-in replacement for the `pinentry` program, used to ask for a passphrase or PIN. Note that `/pkg/pinentry` itself holds no Go files; `cli` is the only package under it.
- `/pkg/protect`: Provides an interface to the `pledge` syscall, used to limit the system calls the process can make. `pledge` exists only on OpenBSD; this package is a no-op everywhere else.
- `/pkg/pwgen`: Contains a pure-Go implementation of the `pwgen` utility.
- `/pkg/qrcon`: Implements a QR code ANSI printer for displaying QR codes on the console.
- `/pkg/set`: Contains a generic set type.
- `/pkg/tempfile`: Contains utility functions for creating and dealing with temp files. It attempts to be more secure than the normal temp file functions from the stdlib. Prefer those over the stdlib.
- `/pkg/termio`: Contains functions for interacting with the user of the terminal.

## Conventions

Commit messages, versioning, branch and tag names, and file naming are specified in [docs/conventions.md](docs/conventions.md). Observe these rules in particular:

- Use only the listed commit types: `feat fix security perf refactor revert deps docs test build ci chore`. The list is closed. `otp`, `age`, `fscopy`, `bug` and `openbsd` appear as types in the history; they are scopes and must be written as such.
- Use `!` and a `BREAKING CHANGE:` footer only for a break in the CLI. Mark a break confined to the `pkg/gopass` Go module with a `PKG-BREAK:` footer and no `!`. The first forces a major release; the second does not.
- Write the pull request title as a valid Conventional Commit. Pull requests are squash-merged, so the pull request title is the string that reaches `CHANGELOG.md`, not the individual commit subjects.
- Every commit must include a `Signed-off-by: Your Name <your@email.com>` trailer required by the [Developer Certificate of Origin](https://developercertificate.org/); use `git commit --signoff` to add it.
- Agents SHOULD identify themselves by including their harness and model being used in every commit message.

## Libraries and Frameworks

- Avoid introducing new external dependencies unless absolutely necessary.
- If a new dependency is required, please state the reason.
- The project is licensed under the terms of the MIT license and we can only add compatible licenses. See [.license-lint.yml](.license-lint.yml) for a list of compatible licenses.
- We must avoid introducing CGo dependencies since this make cross-compiling infeasible.

## Security & Hardening Practices

Refer to [docs/security.md](docs/security.md) for the full threat model (TB-1 through TB-4). Apply the following invariants by default in all new and modified code:

### Treat Repository Content as Untrusted (TB-1)

Everything tracked inside a password store — secret names, paths, `<store>/config`, `<store>/config.worktree`, recipient files (`.gpg-id`, `.age-recipients`), `.public-keys/`, templates (`.pass-template`, `.gopass/create/*.yml`), and secret bodies — can be modified by a remote collaborator or compromised Git host and MUST be treated as untrusted for execution, configuration, and terminal rendering.

### Configuration Scopes & Mounts

- **Default-deny store config:** Only keys explicitly listed in `config.IsStoreConfigAllowed` (`internal/config/config.go`) may be read from or written to `<store>/config`. `[include]`/`[includeIf]` directives are disabled on store configs (`NoLocalIncludes = true`).
- **User-only security settings:** Read backend, crypto, mount, editor, hook, template, age/gpg, and network options strictly from user-controlled scopes (`config.UserBool`, `config.UserString`, `config.UserInt`, `config.UserStrings`).
- **Monotonic tightening:** For protective allowlisted keys (`core.readonly`, `show.safecontent`, `recipients.check`, `generate.strict`, `generate.symbols`, `generate.length`, `pwgen.xkcd-len`, `show.hidden-keys`), use `config.UserOrStoreBool`, `config.UserOrStoreInt`, or additive union so a store can tighten but never weaken user protections.
- **Mount safety:** Validate mount aliases and canonical/symlink paths before persisting mounts; never fall through to the root store when a mount fails to load.

### Path Containment, Filesystem & IPC Hygiene

- **Validate secret names:** Pass secret names through `store.ValidateSecretName` across read, write, move, copy, link, delete, revision, and template paths (rejects `..`, `.`, control/NUL chars, backslashes, leading/trailing/double slashes, leading dashes, Windows drive/device names, and reserved VCS/store metadata including `.git`, `.jj`, `.fslckout`, `_FOSSIL_`, and NTFS 8.3 short aliases).
- **Symlink & root boundaries:** Contain all store file operations inside the store root using `Lstat` / `O_NOFOLLOW`, reject symlinks escaping the store root, avoid `os.Chdir`, and handle symlinked store-root ancestors (e.g. macOS `/var` -> `/private/var`) when mapping paths.
- **Read-only & non-destructive mutations:** Enforce `core.readonly` (via `config.UserOrStoreBool`) on every mutation path, refuse destructive operations on the store root, require confirmation for overwrites/deletions, and pass raw decrypted bytes unchanged when re-encrypting, moving, copying, or converting secrets.
- **Private files, tempfiles & sockets:** Write private/secret/cache/log files atomically with `0o700` dirs, `0o600` files, `O_EXCL`/`O_NOFOLLOW`, and `fsync` (prefer `fsutil.WritePrivateFile` and `pkg/tempfile` over stdlib; do not mutate process-wide `umask`). Run tempfile/ramdisk cleanup with `context.WithoutCancel` and signal traps (`SIGINT`, `SIGTERM`, `SIGHUP`). Bind local IPC sockets via `0o700`/`0o600` + peer-credential checks (`SO_PEERCRED`/`LOCAL_PEERCRED`) on Unix and owner-only NTFS DACLs on Windows (e.g. `agent.ListenSocket`), with connection limits and read/write deadlines.

### Output Sanitization, Completions & Secret Redaction

- **Format-string & terminal safety:** Never pass untrusted strings as format strings to `*Printf`; pass them as `%s` arguments. Wrap untrusted strings rendered to a terminal in `out.Untrusted` (single-line: strips C0/C1 control and Unicode Bidi characters) or `out.UntrustedText` (multi-line: keeps `\n`/`\t`), and bound display length with `out.Truncated`. Preserve raw output when stdout is non-TTY where appropriate.
- **Stdout/stderr & UI boundaries:** Send diagnostic/status/plugin messages to stderr (`out.ToStderr`), prompt for PINs/passphrases via pinentry rather than bare prompts where applicable, render HTML reports with `html/template`, neutralize formula-like CSV cells, send desktop notifications as plain text to the current session only, and treat dynamic names as literal data in shell completions (no `compgen -W`, no Zsh `_values`, safe quoting and `--`).
- **No secret leaks:** Never include secrets, OTP URIs/seeds, HIBP hashes, clipboard checksums, or URL credentials in `debug.Log` or returned errors. Wrap secrets in `SafeStr()`-implementing types (`out.Secret`), gate any secret logging strictly on `debug.IsLogSecretsEnabled()` (only `"1"`/`"true"`), and strip sensitive env vars (e.g. `GOPASS_AGE_PASSWORD`) when spawning detached helpers.

### External Commands, Environment & Templates

- **Subprocess safety:** Invoke external binaries (`gpg`, `git`, `fossil`, `jj`, editors, clipboard/notify helpers) with `exec.Command` and explicit argument slices — never via a shell string. Pass `--` before untrusted positional arguments/paths, validate remote/branch/revision arguments (blocking leading-dash options and unsafe Git protocols like `protocol.ext.allow=never`), resolve editors via `exec.LookPath` with leak-prevention flags (`nomodeline`, no swap/backup/undo), and use process groups for subprocess cancellation.
- **Environment & REPL isolation:** Validate POSIX env var names and block overwriting reserved loader/runtime variables (`PATH`, `LD_*`, `DYLD_*`, `GOPASS_*`, `GNUPGHOME`, `HOME`, `SHELL`, `IFS`, etc.) case-insensitively unless explicitly overridden (`--allow-reserved`). Require an interactive TTY for REPL mode and guard against recursive REPL entry.
- **Template isolation:** Render repository-tracked templates with `tpl.ExecutePublic` by default (no secret lookups unless the user opts in via user-only `templates.read-secrets` or `templates.read-all-secrets`). Require explicit scope flags (`--allow-path` or `--allow-all`) when running `gopass process`.

### Cryptography, Backends, Recipients & Input Bounds

- **Fail-closed backends & keys:** Require `GOPASS_DISABLE_ENCRYPTION=true` for the `plain` backend, never auto-detect experimental storage backends (`cryptfs`, `fossilfs`, `jjfs`), and return explicit errors on missing/ambiguous recipients. Always reject expired, revoked, disabled, invalid, deactivated, or non-encrypting GPG keys (even under `gpg.always-trust`), enforce GPG `--status-fd` invariants, and verify single-key blobs before importing from `.public-keys/`.
- **Recipient pinning & scope:** Keep `recipients.check` v2 hash pinning (bound to crypto backend, relative path, and normalized content) and interactive TOFU diff/ack verification intact; never bypass key-import or recipient-change confirmations with `--yes`, and preserve recipient-scope boundaries across copy/move/link/reference/template operations.
- **Crypto hygiene & bounds:** Never mutate package-level crypto defaults (e.g. Argon2 `DefaultParams`), enforce parameter bounds and minimum 16-byte salts, use `crypto/rand` for IDs/secrets (use non-crypto hashes like FNV-1a for non-security identifiers such as lock filenames rather than truncated SHA-256), and bound untrusted inputs, parsers (depth/size/line limits), and HTTP responses (TLS, redirect/host/size caps, timeouts).

## Testing instructions

- Always run `make test` (runs with `-race`) and `make codequality` (includes `gosec`, `bidichk`, `bodyclose`, etc.) before submitting.
- Run `make fmt` to properly format the code. Run this before `make codequality`.
- Before mailing a PR run `make test-integration`.
- Guard shared mutable state with locks (`sync.RWMutex`/`sync.Mutex`), use `out.WithWriter` instead of mutating global writers in parallel tests, and avoid narrowing integer casts on parsed unsigned values (compare as `uint64` before narrowing for 32-bit/CodeQL safety).
- Cross-platform test rules: register `t.Cleanup` in LIFO order so open file handles (e.g. `debug.Reinit`) close before `t.TempDir()` removal on Windows; lower KDF cost parameters (Argon2/scrypt) in `TestMain` only *after* asserting production defaults remain intact so `-race` tests do not OOM or time out; guard POSIX file-mode assertions on Windows; account for symlinked temp dirs on macOS (`/var` -> `/private/var`).
- Add or update native fuzz tests (`*_fuzz_test.go`) when modifying parsers for untrusted inputs.
