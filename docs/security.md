# Security, Known Limitations, and Caveats

This project aims to provide a secure and dependable credential store that can be used by individuals or teams.

We acknowledge that designing and implementing bullet-proof cryptography is very hard and try to leverage existing and proven technology instead of rolling our own implementations.

## Security Goals

* **Confidentiality** — Ensure that only authorized parties can understand secret contents.
  * gopass protects the content of secrets using [GNU Privacy Guard](#gnu-privacy-guard) or [age](backends/age.md).
  * gopass does **not** protect the presence or names of secrets (unless an experimental encrypted-filename storage layer is used). Care must be taken not to disclose confidential information through secret names or directory layout.
* **Integrity** — Detect unauthorized tampering with recipient definitions and prevent untrusted repository data from executing commands or altering security settings.
  * gopass enforces out-of-band recipient hash pinning (`recipients.check`, enabled by default with Trust-On-First-Use) so silent remote changes to recipient files are rejected until explicitly reviewed and acknowledged.
  * gopass does **not** independently guarantee full Git repository integrity or rollback resistance on an untrusted remote; operators who require commit authenticity should enable signed Git commits (`commit.gpgsign = true`).
* **Availability** — Secrets must remain readable by the specified recipients.
  * gopass provides high availability through its decentralized Git-backed design: every authorized device holds a full local copy of the encrypted store.
* **Non-repudiation** — Ensure that involved parties actually transmitted and received messages.
  * gopass makes no attempt to ensure non-repudiation.

### Additional Usability Goals

* Sensible Defaults — Make the safe path the default and require explicit opt-in for weaker or broader-privilege behavior.

## Threat Model

gopass defines four explicit trust boundaries:

1. **TB-1 — Remote and Shared Stores (Collaborators & Git Hosting):**
   Anyone with read access to a Git repository can see secret names, directory structure, and commit history, though not encrypted secret payloads. Anyone with push access to a shared or remote store can modify tracked files — including secret names, recipient files (`.gpg-id`, `.age-recipients`), `.public-keys/`, store templates (`.pass-template`, `.gopass/create/*.yml`), and `<store>/config`. gopass treats all repository-tracked metadata and files as **untrusted** for execution and configuration decisions:
   * Dynamic shell completions treat secret names as literal data without shell evaluation.
   * Store-tracked templates disable cross-secret lookup functions (`get`, `getpw`, `getval`, `getvals`) by default; users may opt in via user-only `templates.read-secrets` (recipient-scoped) or `templates.read-all-secrets`.
   * Repository-tracked `<store>/config` files ignore `[include]`/`[includeIf]` directives and use default-deny: they may only supply `create.default-username` or monotonically tighten safe protective settings (`core.readonly`, `show.safecontent`, `recipients.check`, `generate.strict`, `generate.symbols`, higher `generate.length`/`pwgen.xkcd-len`, additive `show.hidden-keys`); all other security, crypto, mount, backend, display, and password-generation settings are read exclusively from user-controlled scopes.
   * Recipient files (root and subdirectories) are protected by machine-local hash pinning (`recipients.check = true` by default).
   * Store paths and symlinks are strictly constrained to each store root.

2. **TB-2 — Same-Host Multi-User and Same-UID Local Peers:**
   On multi-user hosts, gopass isolates private data from **other OS users** via `0o700` directories, `0o600` files and sockets, symlink-safe (`O_NOFOLLOW` / `Lstat`) file operations, Unix peer-credential checks (`SO_PEERCRED` / `LOCAL_PEERCRED`), Windows per-user DACLs on IPC endpoints, and user-scoped notifications.
   However, processes running under the **same OS user account (UID)** remain inside the local-user trust boundary: a malicious same-UID process can read or modify local configuration and binaries, read the clipboard while a secret is copied, use an unlocked `gpg-agent` or `age-agent`, or interact with the user's D-Bus session (`org.freedesktop.secrets`).

3. **TB-3 — External Formats and Untrusted Inputs:**
   Secrets parsed as YAML, AKV, or MIME, passkey CXF imports, OTP URIs, HIBP dumps, user-supplied templates, and terminal output from store metadata are validated with bounded sizes/nesting depth and sanitized against terminal control and Bidi escape sequences.

4. **TB-4 — Network Endpoints:**
   Network operations (built-in self-updater, HIBP API lookups, GitHub SSH key lookups, Git remotes) enforce TLS, redirect/host/size limits, credential redaction from logs and errors, and cryptographic verification (version-bound GPG-signed checksums for self-updates).

## GNU Privacy Guard

gopass uses [GNU Privacy Guard](https://www.gnupg.org) (or GPG for short) as one of its primary encryption backends (alongside [age](backends/age.md)).
The first production release of GPG was on [September 9th, 1999](https://en.wikipedia.org/wiki/GNU_Privacy_Guard#History) and it is mature enough for most security experts to place a high degree of confidence in the software.

With that said, GPG isn't known for being the most user-friendly software.
We try to work around some of the usability limitations of GPG while keeping security in mind.
This means that, in some cases, the project makes explicit, documented trade-offs in order to achieve usability (see [Recipient Validation](#recipient-validation) below).

Since gopass uses GPG to encrypt data, GPG needs to be properly set up beforehand.
(GPG installation is covered in the [gopass installation documentation](setup.md).)
Basic knowledge of how [public-key cryptography](https://en.wikipedia.org/wiki/Public-key_cryptography) and the [web of trust model](https://en.wikipedia.org/wiki/Web_of_trust) work is assumed and necessary.

## Generating Passwords

Password generation uses `crypto/rand` to select random characters (or words) from the configured character classes or wordlists. When a requested length is below 12 characters, gopass emits a warning without blocking legitimate short-code use cases (see [ADR A-06](adr/A-06-minimum-password-length.md)).

## git history and local files

Please keep in mind that by default, gopass stores its encrypted secrets in git.
*This is a deviation from the behavior of `pass`, which does not force you to use `git`.* This has important implications.

First, it means that every user of gopass (and any attacker with access to your git repo) has a local copy with the full history.
If you revoke access to a store from a user and re-encrypt the whole store, this user won't be able to access any *changed* or *added* secrets — but they'll always be able to access
secrets by checking out old revisions from the repository.

**If you revoke access from a user you SHOULD change all secrets they had access to!**

## Private Keys Required

Please note that we try to make it hard to lock yourself out from your secrets.
To ensure that a user is always able to decrypt their own secrets, gopass requires that the user has at least one private key available (that matches the current public keys on file for the password store).

---

## Security Engineering Highlights

The following design decisions and implementation choices contribute positively
to the security posture of gopass. They are documented here both as a record for
maintainers and as guidance for contributors who must preserve these properties.

### Binary Hardening

Official release binaries are built with `-trimpath`, stripped debug symbols
(`-s -w`), `CGO_ENABLED=0`, the `netgo` build tag, and Position-Independent
Executable support (`-buildmode=pie`) on supported release targets (Linux,
macOS, and Windows). Avoiding CGo eliminates C memory-safety vulnerabilities
and keeps cross-compilation reliable.

### External Command, Editor & Shell Completion Hardening

External command invocations — GPG, Git, editors, clipboard helpers, and
notification tools — use `exec.Command` with explicit argument slices rather
than invoking a shell command string, and pass `--` end-of-options separators
before untrusted or user-supplied positional arguments to prevent option
injection. Additional execution boundaries include:

* **Shell completions:** Bash, Zsh, Fish, and OpenBSD ksh completion handlers
  treat dynamic secret, folder, key, template, mount, config, and recipient
  names as literal data (avoiding `compgen -W` and Zsh `_values` evaluation)
  and strip control characters.
* **Editors:** `edit.editor` is read only from user-controlled config scopes,
  resolved via `exec.LookPath` on all platforms (including Windows), and
  invoked with Vim/Neovim leak-prevention flags (`nomodeline`, disabled swap,
  backup, undo, and shada/viminfo files).
* **`gopass env` and REPL:** `gopass env` enforces POSIX identifier syntax,
  blocks overwriting security-sensitive loader/runtime environment variables
  (such as `PATH`, `LD_*`, `DYLD_*`, `GOPASS_*`, `GNUPGHOME`, `HOME`, `SHELL`,
  and `IFS`) case-insensitively from secret keys unless `--allow-reserved` is
  explicitly passed, and interactive REPL mode requires a TTY rather than
  executing piped stdin.

### Signed Update Verification

The built-in updater enforces TLS 1.3 as a minimum protocol version, restricts
HTTP redirects to HTTPS on trusted release hosts, bounds response sizes, and
verifies the downloaded archive's SHA-256 checksum against a `SHA256SUMS` file
whose GPG signature is checked against a hardcoded project public key. Both the
expected release version and exact asset filename are bound into signature and
checksum verification to prevent rollback or cross-release substitution.

### Age Agent Socket Security

The `age` agent creates its runtime directory with `0o700` permissions and
binds its Unix domain socket with `0o600` permissions atomically (avoiding
bind-before-chmod races). Before connecting, clients verify parent directory
ownership and permissions, inspect the socket with `Lstat` (refusing symlinks
and verifying `ModeSocket`, `0o600`, and owning UID), and check peer
credentials (`SO_PEERCRED` on Linux, `LOCAL_PEERCRED` on macOS/BSDs). On
Windows, socket permissions are restricted with per-user NTFS DACLs and
verified before use. The agent enforces per-connection read/write deadlines and
a concurrency cap, and its launcher strips `GOPASS_AGE_PASSWORD` from the
detached daemon environment and resolves its executable path safely.

### Clipboard Auto-Clear

Copying a secret spawns a detached `unclip` helper (detached on Windows as well,
with sensitive environment variables stripped and PID-file predecessor tracking)
that sleeps for `core.cliptimeout` seconds and then erases the clipboard. Before
clearing, it verifies an Argon2id checksum of the current clipboard contents so
it does not erase unrelated data copied afterwards (`gopass unclip --force`
clears unconditionally).

Where supported by the platform, gopass requests clipboard-manager history
suppression:

* **macOS:** Uses native pasteboard APIs directly (without passing secrets
  through `/bin/sh`) with `org.nspasteboard.ConcealedType` /
  `org.nspasteboard.TransientType` markers.
* **Windows:** Sets `ExcludeClipboardContentFromMonitorProcessing` and
  `CanIncludeInClipboardHistory` formats when writing secrets.
* **Linux / BSDs:** Sets password-manager hints where supported by the active
  clipboard tool/compositor.

*Caveat:* History suppression is cooperative and depends on the active desktop
environment or clipboard manager honoring those hints. Any process running
under the same OS user account can still read the clipboard during the timeout
window.

### Debug Log Secret Protection

Types holding secret material implement `SafeStr()`, which returns `"(elided)"`
unless explicit secret logging is enabled. Debug log files (`GOPASS_DEBUG_LOG`)
are created with `0o600` permissions without following symlinks, and sensitive
command-line arguments, URL credentials, OTP seeds, HIBP hashes, and clipboard
checksums are scrubbed from debug logs and error messages.

Full secret values are written to debug logs **only** when
`GOPASS_DEBUG_LOG_SECRETS` is explicitly set to `"1"` or `"true"`
(case-insensitive). Values such as `"0"`, `"false"`, `"no"`, or `"off"` do
**not** enable secret logging.

### Temporary File Security

Temporary files created for editor sessions and temporary decryption are placed
in private `0o700` directories with `0o600` exclusive (`O_EXCL`) file modes:

* **Linux:** Verifies via `statfs` that `/dev/shm` is backed by `tmpfs`
  (`TMPFS_MAGIC`) before placing temporary files there, and emits a warning if
  falling back to a persistent temporary directory.
* **macOS:** Mounts a private RAM disk via `hdiutil` and unmounts it on exit
  using a non-cancellable cleanup context (`context.WithoutCancel`) so
  cancellation or errors do not leak mounted volumes.
* **Signal handling:** `SIGINT`, `SIGTERM`, and `SIGHUP` are trapped so
  deferred temporary-file and ramdisk cleanup runs on termination.

*Platform caveats:* On **Windows** and **BSDs (including OpenBSD)**, temporary
files are created in the OS temporary directory on persistent storage rather
than a RAM-backed filesystem. On Windows, POSIX `0o700`/`0o600` mode bits do
not enforce NTFS ACLs; users on Windows and BSDs should ensure their temporary
directory is private to their user account and rely on full-disk encryption.
See also [ADR A-08](adr/A-08-shred-modern-storage-limitations.md) regarding
the limitations of software `Shred()` on SSDs and copy-on-write filesystems.

### Recipient Validation

Before encrypting to GPG keys, gopass validates every recipient key and fails
closed on key-listing errors: expired, revoked, disabled, invalid, and
non-encrypting keys are **always** rejected, preventing silent encryption to
unusable keys.

By default, `gpg.always-trust` is `true` (configurable via user-only config
`gpg.always-trust`) so keys without a Web-of-Trust certification path work out
of the box in team workflows. Setting `gpg.always-trust` to `false` enables
standard GPG Web-of-Trust validation in addition to the mandatory usability
checks. Public keys imported from `.public-keys/` have their fingerprints
verified against the expected recipient identifier before being imported into
the local keyring.

### Recipient File Integrity (Hash Pinning)

Recipient files (`.gpg-id`, `.age-recipients`, etc.) live inside the store
repository and define which public keys secrets are encrypted to. Because they
are versioned with the repository, an attacker with write access to a remote
could add an unauthorized key so future writes encrypt to them as well.

gopass defends against this with out-of-band hash pinning, **enabled by
default** (`recipients.check = true`, read strictly from user-controlled config
scopes):

1. **Versioned digest binding.** Whenever gopass reads or writes recipient
   files, it computes a versioned SHA-256 digest (`v2:`) binding the crypto
   backend name, the relative recipient-file path (covering both root and
   subdirectory recipient files), and the normalized recipient file content.
   Binding the crypto backend name prevents cross-backend downgrade swaps
   (such as renaming `.gpg-id` to `.plain-id`).

2. **Out-of-band local storage.** Pins are written to the user's machine-local
   config file (`~/.config/gopass/config`), outside the Git repository, under
   `recipients.hash` (or `recipients.<alias>.hash` for mounts, plus per-subdir
   entries). A remote attacker cannot alter these values.

3. **Trust-On-First-Use (TOFU) & verification on load.** The first time a store's
   root recipients file is loaded without an existing pin, gopass pins it
   automatically. On every subsequent load — and for any unpinned subdirectory
   recipients file — a mismatch aborts with `ErrInvalidHash`, preventing silent
   encryption to an unreviewed recipient set.

4. **Interactive acknowledgement.** Legitimate changes pushed by teammates can
   be inspected and accepted with `gopass recipients ack` (which iterates all
   stores when `--store` is omitted). This command displays the store, file
   path, hash change, and added/removed recipient diff, requires explicit
   confirmation before updating the local pin, and re-verifies the recipients
   file against TOCTOU modification after confirmation.

### User-Only Configuration, Templates & Backend Gating

* **Configuration trust boundary:** Repository-tracked `<store>/config` and
  `<store>/config.worktree` files ignore `[include]`/`[includeIf]` directives
  and enforce default-deny: store configs may only supply
  `create.default-username` or monotonically tighten safe protective settings
  (`core.readonly`, `show.safecontent`, `recipients.check`, `generate.strict`,
  `generate.symbols`, higher `generate.length` / `pwgen.xkcd-len`, and
  additive `show.hidden-keys`). All other settings — including crypto, storage
  backend, mounts, hooks, editor, password generation, audit, clipboard, and
  display options — are read strictly from user-controlled scopes
  (`env > global > system > preset`). Per-mount overrides live in the user's
  machine-local config under `store.<mount>.<key>`.
* **Template isolation:** Store-tracked templates (`.pass-template` and
  `.gopass/create/*.yml`) are rendered with `PublicFuncMap()` by default and
  cannot call cross-secret lookup functions (`get`, `getpw`, `getval`,
  `getvals`). Users can opt in via user-only `templates.read-secrets = true`
  (restricting lookups to secrets in the same store with the same recipients
  file) or `templates.read-all-secrets = true` (unrestricted). `gopass process`
  fails closed unless `--allow-path` is given to restrict accessible secret
  prefixes, or `--allow-all` is explicitly passed for trusted templates.
* **Backend gating:** The unencrypted `plain` crypto backend is disabled unless
  `GOPASS_DISABLE_ENCRYPTION=true` is set in the environment (and logs a
  prominent warning when active). Experimental storage backends (`cryptfs`,
  `fossilfs`, `jjfs`) are never auto-detected from repository contents and
  require explicit user-local `storage.backend` or `--storage` selection.

### OpenBSD Pledge

On OpenBSD, gopass calls `protect.Pledge("stdio rpath wpath cpath tty proc
exec fattr unix")` at startup to restrict the process to the minimal required
syscall set. Network promises (`inet`, `dns`) are intentionally excluded;
`unix` is included so gopass can communicate over local Unix-domain sockets
(such as `age-agent` and `ssh-agent`).

### Age Keyring Protection

`age.keyring-identities`, `age.keyring-recipients`, and all other `age.*`
options are security-sensitive, machine-local settings read exclusively from
user-controlled configuration scopes (never from `<store>/config`). The
bootstrap identity file must be trusted and kept independent of the encrypted
keyring. Plugin identities may invoke a corresponding age plugin executable;
its installation and executable search path must also be trusted. Recipient
review does not approve or validate plugin executables, bootstrap files, or
their contents.

Adding an attacker-controlled keyring recipient does not unlock existing
ciphertext. However, a subsequent identity update or re-encryption could
encrypt the software identities to that recipient. Verifying that the
replacement can be decrypted prevents accidental lockout, not unauthorized
additional access. For this reason, recipient-protected writes require manual
review of a new or changed recipient set (with untrusted SSH key comments
sanitized before display), and recipient label invariants
(`age.RecipientWithLabels`) are preserved. Approval is bound to the current
ciphertext in a local record, so missing or stale records require review again.

This confirmation offers defense in depth and protection against mistakes under
the local-user trust boundary. It does not defend against a same-UID attacker
who can rewrite the approval record or replace gopass and its plugins.
Same-user local processes can use an unlocked agent. Hardware authentication
protects opening the keyring; the software identities are available to the
agent in memory during the unlocked session. Locking releases the references,
clears short-lived key byte buffers where feasible, and invalidates pending
authentication, without guaranteeing immediate zeroization of immutable Go
strings or GC-managed copies.

### Linux Secret Service (`org.freedesktop.secrets`) Trust Boundary

On Linux, `gopass secret-service serve` exposes the freedesktop.org Secret
Service API on the user's D-Bus session bus (see [ADR A-11](adr/A-11-secret-service.md)).
In accordance with the D-Bus session-bus model, **any process running under the
same OS user account (UID)** can connect to the daemon.

Within that boundary, the daemon enforces:

* **Prefix & collection isolation:** Item and collection paths are strictly
  contained below the configured `--prefix`, preventing traversal outside the
  prefix or aliasing the volatile `session` collection onto persistent Git
  storage.
* **Namespace & lock enforcement:** Internal `_ss_*` metadata keys are isolated
  from user attributes, `Locked` state is enforced on reads and mutations, and
  DH transport sessions use constant-time PKCS#7 validation, zero key material
  on close, reject post-close operations, and bound active session counts.
* **Attribute exposure notice:** Per the Secret Service specification, item
  lookup `Attributes` are stored as KV metadata fields inside each encrypted
  gopass secret and cached in daemon memory so `SearchItems` works without
  decrypting every entry on each query. Applications must not store confidential
  secret values in lookup attributes.
