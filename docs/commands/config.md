# `config` command

The config command allows displaying and altering configuration options.

Note: To manage mounts use `gopass mounts`.

## Synopsis

```bash
gopass config
gopass config generate.autoclip
gopass config generate.autoclip false
gopass config --unset generate.autoclip
gopass config unset generate.autoclip
```

## Subcommands

| Subcommand      | Description                                              |
|-----------------|----------------------------------------------------------|
| `unset <key>`   | Remove a configuration key.                              |

## Flags

| Flag      | Description                                              |
|-----------|----------------------------------------------------------|
| `--store` | Read or write options for the given sub-store.           |
| `--unset` | Remove the given configuration key.                      |
