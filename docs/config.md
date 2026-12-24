# Configuration

## Environment Variables

Some configuration options are only available through setting environment variables.

| **Option**                   | **Type** | **Description**                                                                                                                                                   |
| ---------------------------- | -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `CHECKPOINT_DISABLE`         | `bool`   | Set to any non-empty value to disable calling the GitHub API when running `gopass version`.                                                                       |
| `GOPASS_AGE_PASSWORD`        | `string` | Set to any value (including the empty string) to use as a password for the age identity file containing your secret age identities.                               |
| `GOPASS_AGE_STDIN_PASSPHRASE` | `bool`   | Set to any non-empty value to force reading the age identity passphrase from the terminal instead of pinentry. Intended for scripted or test environments.        |
| `GOPASS_AUTOSYNC_INTERVAL`   | `int`    | Set this to the number of days between autosync runs.                                                                                                             |
| `GOPASS_CHARACTER_SET`       | `string` | Set to the character set to use for generated passwords. See [Restricting the characters in generated passwords](features.md#restricting-the-characters-in-generated-passwords). |
| `GOPASS_CLIPBOARD_CLEAR_CMD` | `string` | Use an external command to remove a password from the clipboard. See [GPaste](usecases/gpaste.md) for an example                                                  |
| `GOPASS_CLIPBOARD_COPY_CMD`  | `string` | Use an external command to copy a password to the clipboard. See [GPaste](usecases/gpaste.md) for an example                                                      |
| `GOPASS_CONFIG_NO_MIGRATE`   | `bool`   | Do not attempt to migrate old gopass configs and option names                                                                                                     |
| `GOPASS_CONFIG_NOSYSTEM`     | `bool`   | Do not read `/etc/gopass/config` (if it exists)                                                                                                                   |
| `GOPASS_CONFIG`              | `string` | Set this to the absolute path to the configuration file                                                                                                           |
| `GOPASS_CPU_PROFILE`         | `string` | Path to write a CPU Profile to. Use `go tool pprof` to visualize.                                                                                                 |
| `GOPASS_DEBUG_FILES`         | `string` | Comma separated filter for console debug output (files)                                                                                                           |
| `GOPASS_DEBUG_FUNCS`         | `string` | Comma separated filter for console debug output (functions)                                                                                                       |
| `GOPASS_DEBUG_LOG_SECRETS`   | `bool`   | Set to `1` or `true` (case-insensitive) to enable logging of credentials                                                                                         |
| `GOPASS_DEBUG_LOG`           | `string` | Set to a filename to enable debug logging (only set GOPASS_DEBUG to log to stderr)                                                                                |
| `GOPASS_DEBUG`               | `bool`   | Set to any non-empty value to enable verbose debug output, by default on stderr, unless GOPASS_DEBUG_LOG is set                                                   |
| `GOPASS_DEBUG_VERBOSE`       | `int`    | Set to any integer value larger than zero to increase the verbosity of debug output                                                                               |
| `GOPASS_DISABLE_ENCRYPTION`  | `bool`   | Set to `true` to let gopass open stores that use the `plain` crypto backend, which does not encrypt. Intended for tests only. |
| `GOPASS_EXTERNAL_PWGEN`      | `string` | Use an external password generator. See [Features](features.md#using-custom-password-generators) for details                                                      |
| `GOPASS_FORCE_CHECK`         | `string` | (internal) Force the updater to check for updates. Used for testing.                                                                                              |
| `GOPASS_FORCE_UPDATE`        | `bool`   | Set to any non-empty value to force an update (if available)                                                                                                      |
| `GOPASS_GIT_BACKEND`         | `string` | Select the git backend: `gitfs` (default, git CLI) or `gogit` (pure-Go go-git, no `git` binary required). Aliases `cli`/`cmd` select `gitfs`. Overrides `storage.backend` but not an explicit `--storage` flag. |
| `GOPASS_GPG_BACKEND`         | `string` | Select the OpenPGP backend: `gpgcli` (default, gpg CLI) or `openpgp` (pure-Go OpenPGP, no `gpg` binary required). Aliases `gpg`/`cli` select `gpgcli`. Overrides `crypto.backend` for `.gpg-id` stores, but not an explicit `--crypto` flag. |
| `GOPASS_GPG_BINARY`          | `string` | Set this to the absolute path to the GPG binary if you need to override the value returned by `gpgconf`, e.g. [QubesOS](https://www.qubes-os.org/doc/split-gpg/). |
| `GOPASS_GPG_OPTS`            | `string` | Add any extra arguments, e.g. `--armor` you want to pass to GPG on every invocation                                                                               |
| `GOPASS_HOMEDIR`             | `string` | Set this to the absolute path of the directory containing the `.config/` tree                                                                                     |
| `GOPASS_MEM_PROFILE`         | `string` | Path to write a Memory Profile to. Use `go tool pprof` to visualize.                                                                                              |
| `GOPASS_NO_AUTOSYNC`         | `bool`   | Set this to `true` to disable autosync. Deprecated. Please use `core.autosync`                                                                                    |
| `GOPASS_NO_NOTIFY`           | `bool`   | Set to any non-empty value to prevent notifications                                                                                                               |
| `GOPASS_NO_REMINDER`         | `bool`   | Set to any non-empty value to prevent reminders                                                                                                                   |
| `GOPASS_PW_DEFAULT_LENGTH`   | `int`    | Set to any integer value larger than zero to define a different default length in the `generate` command. By default the length is 24 characters.                 |
| `GOPASS_SSH_DIR`             | `string` | Directory for overriding the default `~/.ssh` for loading ssh keys. NOTE: loading must be enabled with `--age-sshkeys`, or config option `age.sshkeys`.           |
| `GOPASS_UMASK`               | `octal`  | Set to any valid umask to mask bits of files created by gopass                                                                                                    |
| `GOPASS_UNCLIP_CHECKSUM`     | `string` | (internal) Used between gopass and it's unclip helper.                                                                                                            |
| `GOPASS_UNCLIP_NAME`         | `string` | (internal) Used between gopass and it's unclip helper.                                                                                                            |
| `GOPASS_UNCLIP_TOKEN`        | `string` | (internal) Used between gopass and its unclip helper.                                                                                                             |
| `PWGEN_RULES_FILE`           | `string` | (internal) Used for testing the pwgen rules generator.                                                                                                            |

Variables not exclusively used by gopass:

| **Option**             | **Type** | **Description**                                                                                        |
| ---------------------- | -------- | ------------------------------------------------------------------------------------------------------ |
| `PASSWORD_STORE_DIR`   | `string` | absolute path containing the password store (a directory). Overrides `mounts.path`; the per-store config is read from this directory. |
| `PASSWORD_STORE_UMASK` | `string` | Set to any valid umask to mask bits of files created by gopass (GOPASS_UMASK has precedence over this) |
| `EDITOR`               | `string` | command name to execute for editing password entries                                                   |
| `PAGER`                | `string` | the pager program used for `gopass list`. See [Features](features.md#auto-pager) for details           |
| `GIT_AUTHOR_NAME`      | `string` | name of the author, used by the rcs backend to create a commit                                         |
| `GIT_AUTHOR_EMAIL`     | `string` | email of the author, used by the rcs backend to create a commit                                        |
| `NO_COLOR`             | `bool`   | disable color output. See [no-color.org](https://no-color.org) for more information.                   |
| `SSH_KNOWN_HOSTS`      | `string` | Path to an OpenSSH `known_hosts` file consulted by `gogit` and `gopass pair` for SSH host-key verification and fingerprint pinning. |

## Configuration Options

During start up, gopass will look for a configuration file at `$HOME/.config/gopass/config` on unix-like systems or at `%APPDATA%\gopass\config` on Windows. If one is not present, it will create one. If the config file already exists, it will attempt to parse it and load the settings. If this fails, the program will abort. Thus, if gopass is giving you trouble with a broken or incompatible configuration file, simply rename it or delete it.

All configuration options are also available for reading and writing through the sub-command `gopass config`.

- To display all values: `gopass config`
- To display a single value: `gopass config generate.autoclip`
- To update a single value: `gopass config generate.autoclip false`
- To remove a single value: `gopass config --unset generate.autoclip` (or `gopass config unset generate.autoclip`)
- Like many other sub-commands this command accepts a `--store` flag to operate on a given sub-store. The sub-store must be initialized.

### Configuration format

`gopass` uses a configuration format inspired by and mostly compatible with the configuration format used by git. We support
different configuration sources that take precedence over each other, just like [git](https://mirrors.edge.kernel.org/pub/software/scm/git/docs/git-config.html).

#### Configuration precedence

- Hard-coded presets apply if nothing else is set
- System-wide configuration file allows operators or package maintainers to supply system-wide defaults in `/etc/gopass/config`.
- User-wide (aka. global) configuration allows to set per-user settings. This is the closest equivalent to the old gopass configs. Located in `$HOME/.config/gopass/config`
- Per-store (aka. local) configuration allow to set per-store settings, e.g. read-only. Located in `<STORE_DIR>/config`.
- Per-store unversioned (aka `config.worktree`) configuration allows to override versioned per-store settings, e.g. disabling read-only. Located in `<STORE_DIR>/config.worktree`
- Environment variables (or command line flags) override all other values. Read from `GOPASS_CONFIG_KEY_n` and `GOPASS_CONFIG_VALUE_n` up to `GOPASS_CONFIG_COUNT`. Command line flags take precedence over environment variables.

#### Options read from the user-level config only

The per-store config (`<STORE_DIR>/config` and `<STORE_DIR>/config.worktree`) is versioned with the store, so anyone who can push to the store can change it. Per-store configs ignore `[include]`/`[includeIf]` directives and follow a **default-deny** policy: except for `create.default-username` and the monotonically tightened protective options listed below, gopass reads all configuration options exclusively from the environment, user-wide (`~/.config/gopass/config`, including `store.<mount>.<key>` per-mount overrides), and system-wide configs.

In particular, security-sensitive options including:

- `age.agent-enabled`, `age.agent-timeout`, `age.identities`, `age.keyring-identities`, `age.keyring-recipients`, `age.plugins`, `age.sshkeys`, `age.ssh-key-path`, `age.usekeychain`
- `audit.hibp-dump-file`, `audit.hibp-use-api`
- `core.autoimport`, `core.cliptimeout`, `core.follow-references`
- `cryptfs.substorage`, `crypto.backend`, `storage.backend`
- `domain-alias.<from>.insteadOf`
- `edit.editor`
- `generate.autoclip`, `generate.generator`
- `gogit.allow-insecure-http`, `gogit.allow-unsigned-commits`
- `gpg.always-trust`
- `mounts.path`, `mounts.<alias>.path`
- `otp.autoclip`, `otp.onlyclip`
- `passkey.*`
- `show.autoclip`
- `templates.read-secrets`, `templates.read-all-secrets`
- `updater.check`

are never read from a per-store config.

gopass reads these keys only from the user-wide config file (ignoring environment, system-wide, and per-store configs):

- `recipients.hash`, `recipients.idfile`, `recipients.<alias>.hash`, `recipients.<alias>.idfile`

`gopass config --store <store>` refuses to set user-only options in a store config.

A per-store config can make generated passwords stronger, but not weaker:

- `generate.length` and `pwgen.xkcd-len` apply to store-backed generation (`gopass generate`, `gopass create`) only if they are at least the user-level value. Without a user-level value they must be at least the default (`24` characters, `4` words). The standalone `gopass pwgen` command never reads store configs.
- `generate.strict` and `generate.symbols` can turn the option on, but not off.

A per-store config can make these options stricter, but not weaker than the user-level config:

- `core.readonly`: a store can turn it on, not off.
- `recipients.check`: a store can turn it on, not off.
- `show.safecontent`: a store can turn it on, not off.
- `show.hidden-keys`: a store can add keys to the user-level list.

The per-store config of the root store applies to the root store only. Other mounts use their own per-store config and the user-level config.

### Configuration options

This is a list of available options:

| **Option**                      | **Type** | Description                                                                                                                                                                                                                        | _Default_                           |
| ------------------------------- | -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------- |
| `age.agent-enabled`             | `bool`   | Enable the persistent Agent for caching of age identities. This will remove the need to repeatedly enter the passphrase. EXPERIMENTAL. |
| `age.agent-timeout` | `int` | Automatically lock the agent after this many seconds of inactivity. | `0` |
| `age.identities` | `string` | Comma-separated list of age recipients (`age1...`) in the preferred order for decryption. Identities whose recipient is listed here are tried first, in the given order, before all remaining identities. Only public recipient strings are stored, never secret key material. Can be set interactively with `gopass age identities sort`. | `` |
| `age.keyring-identities` | `string` | Path to an independent, plaintext age identity file used to unlock a recipient-encrypted identity keyring. Supports age plugin identities for hardware authentication. A leading `~/` is expanded. | `` |
| `age.keyring-passphrase-attempts` | `int` | How often the keyring passphrase may be entered before unlocking fails. A mis-typed passphrase is asked again up to this many times; a corrupted keyring is not retried. Values below `1` fall back to the default. | `3` |
| `age.keyring-recipients` | `string` | Comma-separated explicit public age recipients used when writing the identity keyring. Every recipient must be valid. Empty keeps passphrase protection for existing passphrase keyrings; recipient-encrypted keyrings require this setting for writes. | `` |
| `age.plugins` | `string` | Comma-separated names of the age plugins that recipients of a store may use, for example `yubikey,se`. Encrypting to a plugin recipient runs the program `age-plugin-<name>`. Plugins used by your own identities are always allowed. In a terminal gopass asks before it uses another plugin and adds it here. `--yes` answers that question with yes, also without a terminal, and adds the plugin as well. Only read from the environment and the user and system config, never from a store config. | `` |
| `age.recipients-timeout` | `int` | Expire the on-disk cache of the public recipients of your own age identities after this many seconds. `0` disables expiry, and the cache is still rebuilt when your identities change. | `108000` |
| `age.sshkeys`                   | `bool`   | Load SSH keys (identities) from the default SSH directory (`~/.ssh`), or directory set in `GOPASS_SSH_DIR` environment variable.                                                                                                   | `false`                             |
| `age.ssh-key-path`              | `string` | Path to a custom SSH key file, or a directory containing SSH keys, to load as age identities. This in addition to any loaded due to `age.sshkeys` being set to `true`. A leading `~/` is expanded to the home directory.           | ``                                  |
| `age.usekeychain`               | `bool`   | Use the OS keychain to cache age passphrases. `gopass age lock` removes them.                                                                                                                                                       | `false`                             |
| `audit.concurrency`             | `int`    | Number of concurrent audit workers.                                                                                                                                                                                                | ``                                  |
| `audit.hibp-dump-file`          | `string` | Specify a HIBPv2 Dump file (sorted) if you want `audit` to check password hashes against this file.                                                                                                                               | `None`                              |
| `audit.hibp-use-api`            | `bool`   | Set to true if you want `gopass audit` to check your secrets against the public HIBPv2 API. Use with caution. This will leak a few bits of entropy.                                                                                | `false`                             |
| `autopush.interval`             | `string` | Minimum interval between automatic pushes triggered by `core.autopush`, for example `30s`, `1m`, `5m`, or `1h`. A plain integer without suffix is taken as seconds. Set to `0` (or `0s`) to disable rate limiting and push after every write. Only read from user-level config. Explicit `gopass sync` and `gopass push` commands ignore this limit. | `1m`                                |
| `autosync.interval`             | `string` | AutoSync interval, for example `2d`, `4h`, `2m` (for days, hours, minutes). A plain number without suffix is taken as days.                                                                                                        | `3`                                 |
| `core.autoimport`               | `bool`   | Import missing keys stored in the pass repository without asking. Only read from the user-level config. The `--yes` flag does not skip the question. | `false`                             |
| `core.autopush`                 | `bool`   | Automatically run `git push` after a commit to the store (subject to `autopush.interval`). Makes sure your local changes are available on your git remote. | `true`                              |
| `core.autosync`                 | `bool`   | Automatically sync (fetch & push) the git remote on an interval.                                                                                                                                                                   | `true`                              |
| `core.casefold`                 | `bool`   | Normalize secret names to lowercase on case-insensitive filesystems (macOS, Windows). Prevents phantom duplicates and silent overwrites when names differ only in case. On case-sensitive filesystems (Linux) this is a no-op. Opt-in because renaming existing secrets may be disruptive. | `false`                             |
| `core.cliptimeout`              | `int`    | How many seconds the secret is stored when using `-c`. Setting this to `0` disables auto-clear. Only read from the user-level config.                                                                                                                                    | `45`                                |
| `core.exportkeys`               | `bool`   | Export public keys of all recipients to the store.                                                                                                                                                                                 | `true`                              |
| `core.nocolor`                  | `bool`   | Do not use color.                                                                                                                                                                                                                  | `false`                             |
| `core.follow-references`        | `bool`   | Follow references in passwords. You can reference another file using `gopass://path` in store to use that file password. Commands that change a secret keep the reference. Only read from the user-level config.                                                                                                           | `false`                             |
| `core.nopager`                  | `bool`   | Do not invoke a pager to display long lists.                                                                                                                                                                                       | `false`                             |
| `core.noreminder`               | `bool`   | Set to true to disable periodic update reminder. Equivalent to setting `GOPASS_NO_REMINDER`.                                                                                                                                       | `false`                             |
| `core.notifications`            | `bool`   | Enable desktop notifications.                                                                                                                                                                                                      | `true`                              |
| `core.post-hook`                | `string` | This hook is executed after any command invocation.                                                                                                                                                                                | `None`                              |
| `core.pre-hook`                 | `string` | This hook is executed before any command invocation.                                                                                                                                                                               | `None`                              |
| `core.readonly`                 | `bool`   | Disable writing to a store. Note: This is just a convenience option to prevent accidental writes. Enforcement can only happen on a central server (if repos are set up around a central one). A per-store config can turn it on, but not off. | `false`                             |
| `create.default-username`       | `string` | The settings allows users to specify the default username for logins created with `gopass create`.                                                                                                                                 | `None`                              |
| `create.post-hook`              | `string` | This hook is executed right after the secret creation. If the hook exits with a non-zero exit value the generated secret is discarded.                                                                                             | `None`                              |
| `create.pre-hook`               | `string` | This hook is executed right before the secret creation during `gopass create`.                                                                                                                                                     | `None`                              |
| `cryptfs.substorage`            | `string` | Storage backend to use for CryptFS. Only read from the user-level config. | `gitfs` |
| `crypto.backend`                | `string` | Preferred crypto backend to use. Valid values: `gpgcli`, `openpgp`, `age`, `plain` (requires `GOPASS_DISABLE_ENCRYPTION=true`). Only applied when the selected backend handles the store's ID file, and automatically falls back from `gpgcli` to `openpgp` when no `gpg` binary is available. Only read from the user-level config. | `` |
| `delete.post-hook`              | `string` | This hook is run right after removing a record with `gopass rm`.                                                                                                                                                                   | `None`                              |
| `domain-alias.<from>.insteadOf` | `string` | Alias from domain to the string value of this entry. Not read from the per-store config.                                                                                                                            | ``                                  |
| `edit.auto-create`              | `bool`   | Automatically create new secrets when editing.                                                                                                                                                                                     | `false`                             |
| `edit.editor`                   | `string` | This setting controls which editor is used when opening a file with `gopass edit`. Currently not supported at the local config level. It takes precedence over the `$EDITOR` environment variable. This setting can contain flags. | `None`                              |
| `edit.post-hook`                | `string` | This hook is run right after editing a record with `gopass edit`.                                                                                                                                                                  | `None`                              |
| `edit.pre-hook`                 | `string` | This hook is run right before editing a record with `gopass edit`.                                                                                                                                                                 | `None`                              |
| `generate.autoclip`             | `bool`   | Always copy the password created with `gopass generate`. Not read from the config of a store.                                                                                                                                                                           | `false`                             |
| `generate.generator`            | `string` | Default password generator. `xkcd`, `memorable`, `external` or ``. Not read from the config of a store.                                                                                                                                                                 | ``                                  |
| `generate.length`               | `int`    | Default length for generated password. A per-store config can raise it, but not lower it.                                                                                                                                                                                             | `24`                                |
| `generate.strict`               | `bool`   | Use strict mode for generated password. A per-store config can turn it on, but not off.                                                                                                                                                                                            | `false`                             |
| `generate.symbols`              | `bool`   | Include symbols in generated password. A per-store config can turn it on, but not off.                                                                                                                                                                                             | `false`                             |
| `gpg.always-trust` | `bool` | Encrypt to every usable key in the keyring, whatever its validity in the GPG trust model (`--trust-model=always`). Set it to `false` to encrypt only to keys GPG considers valid. Expired, revoked, disabled and invalid keys are never used. Only read from the environment and the user and system config, never from a store config. | `true` |
| `gpg.timeout`                   | `int`    | Maximum time in seconds a single GPG invocation may take, including waiting for passphrase entry in the prompt. Raising this option also raises the deadline that closes the passphrase dialog after one minute, e.g. `600` for ten minutes. Set it to `0` to disable the deadline entirely. | `60`                                |
| `mounts.path`                   | `string` | Path to the root store.                                                                                                                                                                                                            | `$XDG_DATA_HOME/gopass/stores/root` |
| `notify.disable-icon`           | `bool`   | Do not show notification icon (not available on every platform).                                                                                                                                                                   | `None`                              |
| `otp.autoclip`                  | `bool`   | Automatically clip in `gopass otp` by default, while still displaying the codes and timers. Not read from the config of a store.                                                                                                                                        | `false`                             |
| `otp.onlyclip`                  | `bool`   | Automatically clip in `gopass otp` by default, without displaying the OTP codes. This takes precedence over `otp.autoclip`. Requires using `gopass otp --clip=false` to force display the codes. Not read from the config of a store.                                   | `false`                             |
| `passkey.discover-all-mounts`   | `bool`   | Discover passkeys stored in `passkeys/` folders outside `passkey.prefix`, such as in shared mounted stores. Disabled by default so shared mounts cannot inject passkeys into personal relying parties. Not read from the config of a store. | `false`                             |
| `passkey.prefix`                | `string` | Folder new passkeys are written to, as `<prefix>/<rp-id>/<user>`. By default passkeys are only discovered below this prefix; set `passkey.discover-all-mounts` to also discover passkeys in `passkeys/` folders inside other mounted stores. Like all `passkey.*` options, it is only read from the environment, the per-user and the system config, never from the config of a store: anyone who can push to the store could change that. | `passkeys`                          |
| `passkey.signcount`             | `bool`   | Create new passkeys with a signature counter that is incremented and written back with every use. Leave this disabled if the store is used on more than one device: a counter that lags behind makes sites suspect a cloned passkey. Not read from the config of a store. | `false`                             |
| `passkey.user-verification`     | `bool`   | Report a passkey ceremony the user confirmed as user verified. gopass can not verify a user on its own. Only enable this if every use of your store amounts to a verification, e.g. because unlocking it needs a passphrase. If disabled, sites that require user verification can not be used. Not read from the config of a store. | `false`                             |
| `recipients.check`              | `bool`   | Check recipients hash pins (root and subdirectory recipient files, Trust-On-First-Use). A per-store config can turn the check on, but not off. Among the environment, the per-user and the system config the usual precedence applies: the first of them that sets the option decides, so `false` in the environment turns off a check that the per-user config turns on. | `true`                              |
| `recipients.hash`               | `string` | SHA256 hash of the recipients file. Used to notify the user when the recipients files change. Not set, nor read at the local level for security reasons.                                                                           | ``                                  |
| `recipients.idfile`             | `string` | Name of the recipients file `recipients.hash` was taken from, e.g. `.gpg-id`. Written together with the hash, so that the same list in the recipients file of another crypto backend is not accepted. Not set, nor read at the local level. | ``                                  |
| `show.autoclip`                 | `bool`   | Autoclip in `gopass show` by default. Not read from the config of a store.                                                                                                                                                                                              | `false`                             |
| `show.fuzzysearch`              | `bool`   | Automatically start fuzzy search in `gopass show` when an entry is not found.                                                                                                                                                     | `true`                              |
| `show.password`                 | `bool`   | Only display the password in `gopass show` by default, equivalent to the `--password`/`-o` flag. Explicit output flags (`--clip`, `--alsoclip`, `--qr`, `--qrbody`) override it, and `-o=false` restores the full output for a single invocation. | `false`                             |
| `show.post-hook`                | `string` | This hook is run right after displaying a secret with `gopass show`.                                                                                                                                                               | `None`                              |
| `show.safecontent`              | `bool`   | Only output _safe content_ (i.e. everything but the first line of a secret) to the terminal. Use _copy_ (`-c`) to retrieve the password in the clipboard, or _force_ (`-f`) to still print it. A per-store config can turn it on, but not off. | `false`                             |
| `show.hidden-keys`              | `string` (repeatable) | Additional secret field names to redact when `show.safecontent` is enabled. Set this key multiple times to hide multiple fields. The built-in keys (`password`, `totp`, `hotp`, `otpauth`) are always hidden regardless of this setting. Example: `gopass config show.hidden-keys api_token` Keys from a per-store config are added to the user-level ones. | *(none)* |
| `templates.read-secrets`        | `bool`   | Let a store template (`.pass-template` or `create` wizard template) read secrets of the same store that use the same recipients file as the secret it creates. Disabled by default so store templates cannot invoke `get*` lookup functions. Only supported as a global, system or env config option, not at the local level. | `false` |
| `templates.read-all-secrets`    | `bool`   | Let a template (`.pass-template`) read every secret across all stores and recipient scopes. Only supported as a global, system or env config option, not at the local level. | `false` |
| `updater.check`                 | `bool`   | Check for updates when running `gopass version`. Only supported as a global, system or env config option, not at the local level.                                                                                                  | `true`                              |
| `output.internal-pager`         | `bool`   | Use the internal pager `ov`.                                                                                                                                                                                                       | `false`                             |
| `pwgen.xkcd-sep`                | `string` | `xkcd` password generator separator.                                                                                                                                                                                               | ` `                                 |
| `pwgen.xkcd-lang`               | `string` | `xkcd` password generator language.                                                                                                                                                                                                | `en`                                |
| `pwgen.xkcd-capitalize`         | `bool`   | Capitalize the first character of each word. Default is `false`, except when the separator is empty.                                                                                                                               | `false`                             |
| `pwgen.xkcd-numbers`            | `bool`   | Add random numbers after each word.                                                                                                                                                                                                | `false`                             |
| `pwgen.xkcd-len`                | `int`    | The number of words to be generated. For store-backed generation (`gopass generate`, `gopass create`), a per-store config can raise it, but not lower it. Standalone `gopass pwgen` only reads the user-level config. | `4`                                 |
| `pwgen.memorable-capitalize` | `bool` | Capitalize (some) words in memorable passwords generated by `gopass pwgen --memorable`. | `false` |
| `storage.backend`               | `string` | Storage backend to use. Valid values: `gitfs`, `gogit`, `fs`, `fossilfs`, `jjfs`, `cryptfs`. Experimental backends (`cryptfs`, `fossilfs`, `jjfs`) are never auto-detected and must be opted in explicitly via `--storage` or user-level `storage.backend`. Only read from user-level config. | ``  |
| `gogit.allow-insecure-http`     | `bool`   | Allow the `gogit` backend to send credentials over plaintext `http://` remote URLs. Only honored from user-scoped configuration. | `false` |
| `gogit.allow-unsigned-commits`  | `bool`   | Allow the `gogit` backend to create an unsigned commit when `commit.gpgsign=true` is configured but the signature cannot be produced (e.g. no `git` binary). Without this the commit fails, so a team relying on signed history never loses it silently. | `false` |

Furthermore, the following table list the legacy options (starting with v1.15.9) and their new names, their migration should be automatic
unless you've set them at the system level or using Env variables, in which case you'll need to migrate them manually:

| **Legacy option name** | **New option name** | **Version of migration** |
| ---------------------- | ------------------- | ------------------------ |
| `core.showsafecontent` | `show.safecontent`  | v1.15.9                  |
| `core.autoclip`        | `generate.autoclip` | v1.15.9                  |
| `core.showautoclip`    | `show.autoclip`     | v1.15.9                  |
