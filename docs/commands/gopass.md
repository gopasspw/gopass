# `gopass` command

Calling `gopass` without any command argument is a common entry point and
has two different modes.

## Synopsis

```
$ gopass
$ gopass entry
$ gopass -c entry
```

## Modes of operation

* Invoked without any arguments `gopass` will start an interactive REPL shell. This includes zero-setup command completion and passphrase caching (for non-GPG backends).
* Invoked with one argument it will perform a (fuzzy) search and display a list of matches or the secret directly (if exactly one match).
* Invoked with two arguments it will do search and if there is a match display the named key.

## Flags

Note: DO NOT use in scripts! Use `gopass show` instead.

| Flag         | Aliases | Description                                                                                                                |
|--------------|---------|----------------------------------------------------------------------------------------------------------------------------|
| `--clip`     | `-c`    | Copy the password value into the clipboard and don't show the content.                                                     |
| `--alsoclip` | `-C`    | Copy the password value into the clipboard and show the content.                                                           |
| `--password` | `-o`    | Display only the password, or only the token when using `otp`. For use in scripts.                                         |
| `--unsafe`   | `-u`    | Display unsafe content (e.g. the password) even when the `safecontent` option is set. No-op when `safecontent` is `false`. |
| `--yes`      |         | Assume yes on all yes/no questions or use the default on all others. Importing a public key from a store is still asked; set `core.autoimport` to skip that question. |

The `--clip`, `--alsoclip` and `--password` flags can also be used before the `show` and `otp` commands, e.g. `gopass --password show entry`. The `generate` command also supports `--clip` before the command name.

Flags given after the command name take precedence over the same flags given before it. Use `--clip=false` or `--alsoclip=false` to disable copying for a single invocation, even if it is enabled in the configuration. Configuration defaults apply when the corresponding flag is not given in either position.

Note: With `show`, `--clip=N` selects the line to copy, including when given before the command name. With `otp` and `generate` it copies the token or generated password instead.
