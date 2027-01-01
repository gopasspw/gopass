# `fsmove` command

The `fsmove` command is used to move a file from your filesystem into your
password store, erasing it from your local filesystem after having stored it in your encrypted store.

## Synopsis

```bash
$ gopass fsmove ~/test/file data/test/file-entry
$ gopass fsmove data/test/file-entry ~/file
```

## Modes of operation

This command either reads a file from the filesystem and writes the
encoded and encrypted version in the store or it decrypts and decodes
a secret and writes the result to a file. Either source or destination
must be a file and the other one a secret. The source will be wiped
from disk or from the store after it has been copied successfully
and validated. If you don't want the source to be removed use
'gopass fscopy'.

`fsmove` is intended to work with raw files.

### Example
```
$ gopass fsmove ~/test/file data/test/file-entry
$ gopass cat data/test/file-entry
```

See also the docs for the [`cat` action](cat.md).

## Flags

`--force` (`-f`) lets the move proceed after an ambiguity warning when the
file you import or the path you export to is inside the password store
directory or a mounted store. It does not control overwrites.

## Recursive moves (proposal)

The [recursive transfer proposal](fscopy.md#recursive-transfers-proposal)
for issue #2202 also covers `fsmove`. This feature is not yet implemented.

**Moving a tree out of the store would delete the source secrets.**
Use [`fscopy`](fscopy.md) for deployment to keep the secrets in the store.

Before changing anything, `fsmove` would ask once for explicit confirmation,
showing the direction, source and destination roots, number of entries and
what it would remove. The default answer would be no.

1. Copy every entry and verify each destination byte for byte against its
   source. If any copy or verification fails, keep all sources.
2. Only after all entries pass verification, remove the source files on
   import or the source secrets on export.

If a removal fails, earlier removals may already be complete. Later sources
would remain untouched. There would be no automatic rollback.
