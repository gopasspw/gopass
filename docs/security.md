# Security, Known Limitations, and Caveats

This project aims to provide a secure and dependable credential store that can be used by individuals or teams.

We acknowledge that designing and implementing bullet-proof cryptography is very hard and try to leverage existing and proven technology instead of rolling our own implementations.

## Security Goals

* **Confidentiality** - Ensure that only authorized parties can understand the data.
  * gopass attempts to protect the content of the secrets that it manages using [GNU Privacy Guard](#gnu-privacy-guard).
  * gopass does NOT protect the presence of the secrets OR the names of the secrets. Care must be taken not to disclose any confidential information through the
	name of the secrets.
* **Integrity** - Ensure that only authorized parties are allowed to modify data.
  * gopass makes no attempt at protecting the integrity of a store. However, we plan to do this in the future.
* **Availability** - Secrets must always be readable by exactly the specified recipients.
  * gopass provides fairly good availability due to its decentralized nature.
    For example, if your local password store is corrupted or destroyed, you can easily clone it from the Git server again.
    Conversely, if the Git server is offline or is destroyed, you (and your teammates) have a complete copy of all of the secrets on your local machine(s).
* **Non-repudiation** - Ensure that the involved parties actually transmitted and received messages.
  * gopass makes no attempt to ensure this.

### Additional Usability Goals

* Sensible Defaults - This project shall try to make the right things easy to do and make the wrong things hard to do.

## Threat Model

The threat model of gopass assumes there are no attackers on your local machine.
Currently no attempts are taken to verify the integrity of the password store.
We plan on using signed git commits for this.
Anyone with access to the git repository can see which secrets are stored inside the store, but not their content.

## GNU Privacy Guard

gopass uses [GNU Privacy Guard](https://www.gnupg.org) (or GPG for short) to encrypt its secrets.
This makes it easy to build software we feel comfortable trusting our credentials with.
The first production release of GPG was on [September 9th, 1999](https://en.wikipedia.org/wiki/GNU_Privacy_Guard#History) and by now it is mature enough for most security experts to place a high degree of confidence in the software.

With that said, GPG isn't known for being the most user-friendly software.
We try to work around some of the usability limitations of GPG but we always do so keeping security in mind.
This means that, in some cases, the project carefully makes some security trade-offs in order to achieve better usability.

Since gopass uses GPG to encrypt data, GPG needs to be properly set up beforehand.
(GPG installation is covered in the [gopass installation documentation](https://github.com/gopasspw/gopass/blob/master/docs/setup.md).)
However, basic knowledge of how [public-key cryptography](https://en.wikipedia.org/wiki/Public-key_cryptography) and the [web of trust model](https://en.wikipedia.org/wiki/Web_of_trust) work is assumed and necessary.

## Generating Passwords

Password generation uses the same approach as the popular tool `pwgen`.
It uses `crypto/rand` to select random characters from the selected character classes.

## git history and local files

Please keep in mind that by default, gopass stores its encrypted secrets in git.
*This is a deviation from the behavior of `pass`, which does not force you to use `git`.* This has important implications.

First, it means that every user of gopass (and any attacker with access to your git repo) has a local copy with the full history.
If we revoke access to a store from a user and re-encrypt the whole store, this user won't be able to access any *changed* or *added* secrets -- but they'll always be able to access
secrets by checking out old revisions from the repository.

**If you revoke access from a user you SHOULD change all secrets they had access to!**

## Private Keys Required

Please note that we try to make it hard to lock yourself out from your secrets.
To ensure that a user is always able to decrypt his own secrets, gopass requires that the user has at least one private key available (that matches the current public keys on file for the password store).

---

## Security Engineering Highlights

The following design decisions and implementation choices contribute positively
to the security posture of gopass. They are documented here both as a record for
maintainers and as guidance for contributors who must preserve these properties.

### Binary Hardening

gopass is built with Position-Independent Executable (PIE) support, stripped
debug symbols, `-trimpath`, `CGO_ENABLED=0`, and the `netgo` build tag. This
eliminates CGo dependencies (and with them an entire class of memory-safety
issues) and makes cross-compilation straightforward.

### No Shell Injection

Every external command invocation — GPG, Git, and editors — uses
`exec.Command` with a string-slice argument list rather than constructing a
shell command string. This categorically prevents shell-injection attacks even
when user-supplied input reaches command arguments.

### Signed Update Verification

The built-in updater downloads a checksum file, verifies its GPG signature
against a hardcoded project public key, and enforces TLS 1.3 as a minimum
protocol version. An attacker would need both a fraudulent TLS certificate
**and** the project signing key to serve a malicious update.

### Age Agent Socket Security

Before connecting to the age-plugin agent socket, gopass checks that the
socket file has `0o600` permissions and that its owning UID matches the current
process UID. This prevents a local attacker from substituting a malicious
socket.

### Clipboard Auto-Clear

The clipboard helper spawns a detached `unclip` process that sleeps for a
configurable interval and then clears the clipboard. Before clearing, it
re-reads the clipboard and verifies an Argon2id checksum of the expected value
to ensure it only erases secrets it placed there (not content from an
unrelated application the user copied in the meantime).

### Debug Log Secret Protection

All types that hold secret material implement the `SafeStr()` interface, which
returns `"(elided)"` rather than the secret value. The `out` package respects
this interface everywhere. Full secret values are written to the debug log
**only** when `GOPASS_DEBUG_LOG_SECRETS=1` is explicitly set in the
environment.

### Temporary File Security

Temporary files created for editor sessions use `/dev/shm` on Linux, a private
ramdisk on macOS, and `0o600` permissions on all platforms. The files are
deleted in a deferred cleanup step so that even abnormal process exits
minimise the window during which plaintext is on disk.

### Recipient Validation

Before encrypting to a GPG key, gopass validates that the key is usable: it
checks for expiration, revocation, and the presence of an encryption
sub-capability. Expired, revoked, disabled or invalid keys are rejected,
preventing silent encryption to keys that can no longer decrypt.

By default gopass passes `--trust-model=always` to GPG, so a key in your
keyring is used whether or not you signed or trusted it. To make gopass also
require a valid key in the GPG trust model, run
`gopass config gpg.always-trust false`. The option is read from your user
config only; a store cannot change it.

### Recipient File Integrity (Hash Pinning)

The recipients file (`.gpg-id`) lives inside the git repository and lists the
public-key fingerprints/IDs that secrets are encrypted to. Because the file is
git-tracked, a collaborator — or an attacker with write access to the remote
repository — could push a commit that silently adds their own key, causing
future encrypt operations to include them as a recipient.

gopass defends against this with a hash-pinning mechanism:

1. **Hash computation.** Every time gopass writes the recipients file (via
   `gopass recipients add`, `gopass recipients rm`, or `gopass init`), it
   computes the SHA-256 digest of the serialised recipients list.

2. **Local storage.** The digest is written to the **global** (machine-local)
   gopass config file, stored outside the git repository, under the key
   `recipients.hash` (or `recipients.<alias>.hash` for mounted sub-stores).
   The name of the recipients file is stored next to it as `recipients.idfile`,
   so the same list in the file of another crypto backend does not match.
   A hash that an earlier release stored has no file name next to it and
   matches the list in any recipients file, until you run
   `gopass recipients ack` once: it shows that list again and records the name.
   Because the global config file is never committed to git, a remote attacker
   cannot alter the expected value.

3. **Verification on load.** When `recipients.check` is set to `true` (in the
   global config or per-mount config), every load of the recipients file
   recomputes the digest and compares it to the stored value.  If they differ,
   `ErrInvalidHash` is returned and the operation is aborted, alerting the
   operator that the recipients file was modified outside of gopass.

4. **Explicit acknowledgement.** A legitimate change — for example, pulling an
   update that a teammate pushed after running `gopass recipients add` on their
   machine — can be accepted with `gopass recipients ack`.  For every store
   whose list differs from the stored hash, this command prints the list and
   asks whether you accept it. With the global `--yes` flag it accepts every
   list without asking. After the answer the command reads the recipients
   file once more: if it no longer holds the printed list, the command fails
   and does not update the stored hash. Use `--store` to limit it to one
   store.

The combination of out-of-band hash storage and explicit acknowledgement ensures
that the recipients list can only grow silently if the attacker also has
write access to the operator's local machine — at which point the entire
threat model has already collapsed.

### Backend Record

The files of a store select its backends: `.gpg-id` or `.age-recipients`
select the crypto backend, `.gopass-mapping` selects `cryptfs`. These files are
part of the repository, so anyone who can push to it can change them.

gopass records the crypto backend of every store in the per-user config
(`store.<id>.crypto`) on first use, and on `init`, `clone` and `convert`. The
recorded backend is used as long as its recipients file exists. If the files
select another backend, gopass refuses to open the store and prints the
`gopass config` command that accepts the change.

The storage backend is recorded the same way (`store.<id>.storage`): on
`init`, `clone`, `git init` and `convert` with the backend you chose, and when
gopass opens a store. A recorded `jjfs`, `fossilfs`, `cryptfs` or `fs` is used
whatever the files and the config of the store say later, and gopass refuses to
open the store if the files of that backend are gone.

The config of a store never selects `jjfs`, `fossilfs`, `cryptfs` or `fs`.
Without a record, gopass opens a store with the backend its files select:
`cryptfs` if the name mapping exists, else git, else `jjfs`, else `fossilfs`,
else `fs`. Only the user-level `storage.backend` changes that. A fossil
checkout that also holds a `.git` or `.jj` directory is the exception: its
files do not tell which program set it up. Without a record of `jjfs`,
`fossilfs`, `cryptfs` or `fs`, gopass refuses to open it until the user-level
`storage.backend` names the backend to use: `fs`, or a backend whose files
the store holds. A record of `auto` or of a git backend does not settle it.
If the config
of the store names `jjfs`, `fossilfs`, `cryptfs` or `fs` and the files select
another backend, gopass refuses to open the store and prints a
`gopass config` command for either backend. A store set up with
`gopass init --storage jjfs` by a version without the record is refused this
way once, because `jj` keeps a `.git` directory next to `.jj`.

A store that opens as `cryptfs`, `jjfs` or `fossilfs` is recorded as such, also
if a clone recorded a git backend for it before.

Both records need a per-user config that gopass can write. If the write fails,
e.g. because the file is read-only or managed by another tool, gopass opens the
store as its files say and tries again on the next run; only the debug log
(`GOPASS_DEBUG_LOG`) names the failure. No record exists until a write
succeeds, so a change of the files is not noticed. With such a config, add the
two keys yourself. `gopass config` lists them on a machine where gopass could
write them; `<id>` depends on the path of the store only.

### OpenBSD Pledge

On OpenBSD, gopass calls `protect.Pledge("stdio rpath wpath cpath tty proc
exec fattr")` to restrict the set of permitted syscalls to only those
actually needed. This limits the blast radius of any exploitation attempt
on that platform.

### Age Keyring Protection

`age.keyring-identities` and `age.keyring-recipients` are security-sensitive,
machine-local configuration. The bootstrap identity file must be trusted and
kept independent of the encrypted keyring. Plugin identities may invoke a
corresponding age plugin executable; its installation and executable search
path must also be trusted. Recipient review does not approve or validate plugin
executables, bootstrap files or their contents.

Adding an attacker-controlled keyring recipient does not unlock existing
ciphertext. However, a subsequent identity update or re-encryption could encrypt
the software identities to that recipient. Verifying that the replacement can
be decrypted prevents accidental lockout, not unauthorized additional access.
For this reason, recipient-protected writes require manual review of a new or
changed recipient set. Approval is bound to the current ciphertext in a local
record, so missing or stale records require review again.

This confirmation offers defense in depth and protection against mistakes under
the existing trusted-local-machine assumption. It does not defend against an
attacker who can rewrite the approval record or replace gopass and its plugins.
Same-user local processes can use an unlocked agent. Hardware authentication
protects opening the keyring; the software identities are available to the agent
in memory during the unlocked session. Locking releases the references and
invalidates pending authentication, without guaranteeing immediate zeroization
of all private-key copies managed by the Go runtime.
