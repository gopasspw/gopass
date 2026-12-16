# `recipients` commands

The set of `recipients` commands allow managing public keys that are able to
decrypt a given password store. These commands are one of the more unique
`gopass` features and we aim to make working with teams as seamless as possible.

For the full team workflow reference, see
[docs/usecases/team-workflows.md](../usecases/team-workflows.md).

## Synopsis

```
$ gopass recipients
$ gopass recipients list [prefix]
$ gopass recipients add [--store=<store>] <recipient-id>...
$ gopass recipients remove [--store=<store>] <recipient-id>...
$ gopass recipients update [--store=<store>] [<recipient-id>...]
$ gopass recipients canonicalize [--store=<store>]
$ gopass recipients ack [--store=<store>]
```

## Subcommands

### `recipients list`

Lists existing recipients. An optional prefix limits the output to that
recipient subtree, for example `gopass recipients list path/to/subtree`.

Running `gopass recipients` without a subcommand lists all recipients.

### `recipients add` (aliases: `authorize`)

Adds one or more recipients to a store and re-encrypts all secrets so the new
recipients can decrypt them.

Recipient identifiers may be email addresses, short key IDs, or full
fingerprints. gopass normalizes every identifier to its canonical form (full
GPG fingerprint) before storing it in `.gpg-id`, ensuring the entry and the
`.public-keys/<id>` filename always match (see
[ADR A-14](../adr/A-14-team-workflows.md)).

An identifier must select exactly one key. If several keys match, e.g. two
keys with the same email address, gopass lists them and adds none: repeat the
command with the fingerprint of the key you mean. The confirmation shows the
fingerprint of the key that is added.

A `github:<user>` recipient of the [age backend](../backends/age.md) is the
exception: it names a set of SSH keys, not one key. gopass prints the keys it
selects at the moment and stores the identifier itself, not those keys.

Which keys a later encryption uses is decided when it runs. gopass encrypts to
the keys it remembers for that user and that GitHub still lists. It asks
before it remembers a key the user added on GitHub since, and does not use
that key until you accept it. If a download of the key list fails, gopass uses
the cached list, which can hold a key that GitHub no longer lists. The
[age backend](../backends/age.md#features) guide has the rules for the
download and the cache.

The same holds when gopass writes a secret. If a recipients file lists a name,
an email address or a short key ID that several usable keys in your GPG keyring
match, gopass does not encrypt the secret. Replace that line in the recipients
file with the fingerprint of the key you mean.

**Example:**

```
$ gopass recipients add --store team-a alice@example.com
Resolved 'alice@example.com' to canonical key ID '0x1A2B3C4D5E6F'
√ Added 1 recipients
You need to run 'gopass sync' to push these changes
```

**Flags:** `--store` (store to operate on), `--force` (skip confirmation).

### `recipients remove` (aliases: `rm`, `deauthorize`)

Removes a recipient from a store and re-encrypts all secrets. After removal,
the removed recipient can no longer decrypt *new* changes — but they can still
decrypt old revisions from the git history. Always rotate secrets after
removing a recipient.

Removal also performs **recipient-scoped cleanup**: the removed recipient's
`.public-keys/<id>` and legacy `.gpg-keys/<id>` files are deleted. No other
recipient's files are affected.

The recipient is also removed from the recipients files of sub-folders, except
those that fail `recipients.check`. If they are the only recipient of such a
file, nothing is removed: add another recipient to that file or delete it
first.

**Flags:** `--store`, `--force`.

### `recipients update` (aliases: `refresh`)

Re-exports the named recipients' public keys from the local keyring into
`.public-keys/`, overwriting stale copies. Use this after extending an expired
key or adding new subkeys. If no IDs are given, your own key is updated.

The command writes the key to `.public-keys/<entry>`, the file named after the
entry of the recipients file, in these cases:

- You name the key exactly as the recipients file lists it.
- The recipients file lists the key by a key ID or fingerprint of 16 or more
  hex digits. You can then name the key by any ID that selects it alone.

An entry that is a name, an email address or a short key ID is only found if
you type that same entry. If you name such a key by another ID, e.g. its
fingerprint, the command writes `.public-keys/<canonical ID>` and leaves the
file of the entry as it is. If the ID you type, or a name or email address
entry, matches several usable keys, the command fails and writes nothing.

After you revoke a key, name it explicitly: the other users of the store
learn of the revocation from that file with their next `gopass sync`.

**Example:**

```
$ gopass recipients update --store team-a
Refreshing public keys in store "team-a" ...
Updated public key for '0x1A2B3C4D5E6F'.
Done. You may want to run 'gopass sync' to push the updated keys.
```

**Flags:** `--store`.

### `recipients canonicalize` (aliases: `canon`)

Rewrites the `.gpg-id` file of a store so that every recipient ID is in its
canonical (full-fingerprint) form and renames the corresponding
`.public-keys/` files to match. Safe migration — no re-encryption required.
An ID that several keys match is kept and reported. An ID whose key is not in
your keyring is only replaced if the key file the store holds for it is a key
of that ID. gopass shows the replacements and asks before it saves them; use
`--yes` in scripts.

Run this once on existing stores that use non-canonical IDs (email addresses
or short key IDs). After running, use `gopass sync` to publish the changes.

**Flags:** `--store`.

### `recipients ack` (aliases: `acknowledge`)

Updates `recipients.hash` after you validated changes to the recipients list.
For every store whose list differs from the acknowledged one, the command
prints the list and asks whether you accept it. With the global `--yes` flag
it accepts every list without asking. If the recipients file changes while the
question is open, the command fails and does not acknowledge that list.

The command can also change the store: if the content of the recipients file
differs from the list as gopass writes it, the command writes the file again
and commits it.

The command also asks about a list that an earlier release acknowledged by its
hash only. Without `--store` it goes through all stores. This is part of the
experimental recipients hashing feature (see below).

**Flags:** `--store`.

## Common flags

| Flag | Description |
|------|-------------|
| `--store` | Store to operate on. |
| `--force` | Skip confirmation prompts (supported on `add` and `remove`). |

## Important Remarks

WARNING: Removing a recipient can only ever work for new or changed secrets.
When a recipient is removed they will still be able to access anything that
they used to have access to. As a logical consequence one **should** change
all secrets when removing a recipient.

## Recipients hashing

Recipient hash pinning (`recipients.check`) is **enabled by default** and read
exclusively from user-controlled configuration scopes (a store config may turn
it on, never off). gopass computes a versioned SHA-256 digest (`v2:`) binding
the crypto backend name, relative recipient-file path, and normalized content
across both root and subdirectory recipient files (`.gpg-id`,
`.age-recipients`, etc.) and stores the pin in machine-local user configuration
outside the repository.

On first use of a store's root recipients file, Trust-On-First-Use (TOFU)
records the initial pin automatically. Any subsequent out-of-band modification
or unpinned subdirectory recipients file aborts with an invalid-hash error
until you inspect and confirm the changes with `gopass recipients ack`. This
prevents a collaborator or attacker with push access to the remote repository
from silently adding their own key to future writes.

## Key refresh and expiry recovery

When a GPG key expires, other team members will see warnings during sync.
The key owner should extend the key locally and then run:

```
$ gopass recipients update --store <team-store>
$ gopass sync --store <team-store>
```

Other members will pick up the refreshed key on their next `gopass sync`.
The same applies to a revoked key: after `gopass recipients update`, `gopass
sync` offers the revoked copy to the other members for import.
You can check the health of your recipient keys at any time with:

```
$ gopass doctor --recipients
```

See also [ADR A-13](../adr/A-13-expired-gpg-key-handling.md) for details
on expired key handling.
