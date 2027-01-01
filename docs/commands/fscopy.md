# `fscopy` command

The `fscopy` command is used to copy a file from your filesystem into your
password store, while keeping it in clear in your local filesystem after
having stored it in your encrypted store.

## Synopsis

```bash
$ gopass fscopy ~/test/file data/test/file-entry
$ gopass fscopy data/test/file-entry ~/file
```

## Modes of operation

This command either reads a file from the filesystem and writes the
encoded and encrypted version in the store or it decrypts and decodes
a secret and writes the result to a file. Either source or destination
must be a file and the other one a secret.
If you want the source to be removed use 'gopass fsmove'.

`fscopy` is intended to work with raw files.

When the destination is a file on your filesystem, gopass replaces it with a
new file that only you can read (mode `0600`). It does not write through a
symbolic link.

### Example
```
$ gopass fscopy ~/test/file data/test/file-entry
$ gopass cat data/test/file-entry
```

See also the docs for the [`cat` action](cat.md).

## Flags

`--force` (`-f`) lets the copy proceed after an ambiguity warning when the
file you import or the path you export to is inside the password store
directory or a mounted store. It does not control overwrites.

## Recursive transfers (proposal)

**Proposal for issue #2202.** Neither `fscopy` nor [`fsmove`](fsmove.md)
implements `--recursive` (`-r`) yet. Without the flag, both commands would
keep their current single-file behavior.

With `-r`, either command would take exactly two directories. Specify one
as an absolute or explicitly relative filesystem path (such as `./keys`)
and the other as a store-relative directory. Put the filesystem path first
to import the whole tree or second to export it. Two bare names or two
explicit filesystem paths would be rejected.

As with [`copy`](copy.md) and [`move`](move.md), a trailing slash on the
source would determine whether to include the directory name.

* `dir` would copy the directory to `DEST/dir/<relative>`.
* `dir/` would copy its contents to `DEST/<relative>`.

`DEST` would always be a directory. Empty directories would be omitted.

### Proposed examples

Suppose the store contains `baz/bar/sec1`, `foo/bar/sec2` and `foo/baz/sec3`
under `deploy`. Each example assumes a fresh destination.

| Proposed command | Result |
|---|---|
| `gopass fscopy -r deploy/ ./out` | Writes `out/baz/bar/sec1`, `out/foo/bar/sec2` and `out/foo/baz/sec3` as plaintext. Keeps all three secrets. |
| `gopass fscopy -r deploy ./out` | Writes the same tree under `out/deploy/`. |
| `gopass fscopy --recursive ./out/ restored` | Imports the first example's tree under `restored/`, including `restored/baz/bar/sec1`. Keeps all local files. |

### Safety and failures

Both commands would check the entire batch before writing anything. A
symbolic link, a special file or an existing file or secret at any target
path would abort the batch. Neither command would overwrite, merge or
silently skip entries. Exports would create private files (mode `0600`)
and directories (mode `0700`).

The batch would stop at the first failure without rolling back completed
work. Inspect both the source and destination before retrying.
