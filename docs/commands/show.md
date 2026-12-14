# `show` command

The `show` command is the most important and most frequently used command.
It allows displaying and copying the content of the secrets managed by gopass.

## Synopsis

```
$ gopass show entry
$ gopass show entry key
$ gopass show entry --qr
$ gopass show entry --password
```

## Modes of operation

* Show the whole entry: `gopass show entry`
* Show a specific key of the given entry: `gopass show entry key` (only works for key-value or YAML secrets)

## Flags

Flag | Aliases | Description
---- | ------- | -----------
`--clip` | `-c` | Copy the password value into the clipboard and don't show the content.
`--alsoclip` | `-C` | Copy the password value into the clipboard and show the content.
`--qr` | | Encode the password field as a QR code and print it. Note: When combining with `-c`/`-C` the unencoded password is copied. Not the QR code.
`--qrbody` | | Encode the entire body (all lines after the first) as a QR code and print it.
`--unsafe` | `-u`, `-f` | Display unsafe content (e.g. the password) even when the `safecontent` option is set. No-op when `safecontent` is `false`. `-f` is a deprecated alias kept for backward compatibility.
`--safe` | `-s` | Hide unsafe content (e.g. the password) even when the `safecontent` option is `false`. Overrides the config value for this invocation.
`--password` | `-o` | Display only the password. For use in scripts. Takes precedence over other flags. Use `-o=false` to override the `show.password` config option for this invocation.
`--revision` | `-r` | Display a specific revision of the entry. Use an exact version identifier from `gopass history` or the special `-<N>` syntax. Does not work with native (e.g. git) refs.
`--noparsing` | `-n` | Do not parse the content, disable YAML and Key-Value functions.
`--nofuzzysearch` | | Do not start fuzzy search if the requested entry is not found.
`--nosync` | | Disable auto-sync for this invocation.
`--chars` | | Display selected characters from the password.
`--renew-expired` | | On an expired current entry, ask for a replacement token privately and a future provider expiry, then save before displaying.

## Opt-in expired-token renewal

```sh
gopass show --renew-expired github.com/work
```

This reads explicit `expire` metadata using the same RFC3339/date-only UTC
rules as `audit --expiry-days`. Missing metadata or a future expiry does not
prompt. Invalid metadata returns an error rather than showing an unchecked
token. Ordinary `show` is unchanged.

For an expired entry, obtain a new token from the provider's settings page,
enter it twice at hidden terminal prompts, then enter a future expiry. Both
values are saved together under the same entry, preserving other metadata.
Cancellation, invalid input, and save failure return an error without showing
the expired token or reporting successful renewal. The normal output/clipboard
options apply only after a successful save; they may reveal the new token.

Renewal requires interactive terminal input and rejects piped stdin or `--yes`
for an expired entry. Key lookups, historical revisions, and `--noparsing` cannot
be combined with renewal. Renew linked/referenced entries at their direct name.
It does not validate the new token against a provider or automatically refresh
OAuth tokens. Use a distinct entry for each GitHub/GitLab account.

## Details

This section describes the expected behaviour of the `show` command with respect to different combinations of flags and
config options.

Note: This section describes the expected behaviour, not necessarily the observed behaviour.
If you notice any discrepancies please file a bug and we will try to fix it.

Note: On a terminal, `gopass show` strips control characters other than newline and tab from the content, so that a secret cannot send escape sequences to the terminal. Piped or redirected output keeps the exact bytes.

Note: The parser ensures every parsed secret contains a terminating newline, even if the stored content did not. On a terminal, `gopass show` ensures the output ends with a single trailing newline without doubling an existing one. When piping output to another command (`gopass show entry | …`), full secrets preserve the terminating newline, while single-value lookups (`-o` and `gopass show entry key`) and `safecontent` output do not append a trailing newline.

* When no flag is set the `show` command will display the full content of the secret and will parse it to support key-value lookup and YAML entries.
  If the `safecontent` option is set to `true`, the password line is omitted and sensitive fields (by default `hotp`, `otpauth`, `passkey`, `password`, and `totp`, plus any `unsafe-keys` or `show.hidden-keys`) are replaced with `*****`.
  Using the `--unsafe` flag will reveal these fields even if `safecontent` is enabled. `--password` takes precedence of `safecontent=true` as well and displays only the password.
* The `show.password` config option (`false` by default) makes password-only output the default, as if `--password` was given — for both `gopass show SECRET` and the implicit `gopass SECRET` form. The explicit output flags `--clip`, `--alsoclip`, `--qr` and `--qrbody` take precedence over it, as does any explicit `--password`/`-o` value: use `-o=false` (or `--password=false`) to display the full secret for a single invocation. Note that `-u`/`--unsafe` does *not* cancel it (it only affects the `safecontent` behaviour), that it wins over `safecontent=true` (the password is printed), that combined with `show.autoclip` the password is copied *and* printed (like `-C -o`), and that entries without a password line (e.g. YAML-only secrets) fail with an error, just like `-o` — use `-o=false` to display them.
* The `--noparsing` flag will disable all parsing of the output, this can help debugging YAML secrets for example, where `key: 0123` actually parses into octal for 83.
* The `--clip` flag will copy the value of the `Password` field to the clipboard and doesn't display any part of the secret.
* The `--alsoclip` option will copy the value of the `Password` field but also display the secret content depending on the `safecontent` setting, i.e. obstructing the `Password` field if `safecontent` is `true` or just displaying it if not.
* The `--qr` flags operates complementary to other flags. It will *additionally* format the value of the `Password` entry as a QR code and display it. Other than that it will honor the other options, e.g. `gopass show --qr` will display the QR code *and* the whole secret content below. One special case is the `-o` flag, this flag doesn't make a lot of sense in combination, so if both `--qr` and `-o` are given only the QR code will be displayed.
* When an entry is not found, `gopass show` can start an interactive fuzzy search by default. This can be disabled globally with `show.fuzzysearch=false` or for one invocation via `--nofuzzysearch`.
* Since gopass plans to supports different RCS backends we do not support arbitrary git refs as arguments to the `--revision` flag. Using those might work, but this is explicitly not supported and bug reports will be closed as `wont-fix`. There are two issues with using arbitrary git refs is that (a) this doesn't work with non-git RCS backends and (b) git versions a whole repository, not single files. So the revision `HEAD^`
  might not have any changes for a given entry. Thus we only support specifc revisions obtained from `gopass history` or our custom syntax `-N` where N is an integer identifying a specific commit before `HEAD` (cf. `HEAD~N`).

## Exit codes

| Code | Meaning |
|-----:|---------|
| 0 | Secret displayed successfully |
| 1 | Revision list could not be retrieved; or QR encoding failed |
| 2 | No name provided |
| 10 | Secret not found; or requested YAML key, line, or password field not found |
| 11 | Secret could not be decrypted |

See [docs/exit-codes.md](../exit-codes.md) for the full table.

## Parsing and secrets

Secrets are stored on disk as provided, but are parsed upon display to provide extra features such as the ability
to show the value of a key using:  `gopass show entry key`.

The active formats are split into 2 categories (plain secrets without `: ` key-value lines are handled by the key-value format):
 - the key-value (AKV) type, which preserves the original layout when displayed directly and allows querying the value of a specific key (with `safecontent` enabled, keys are printed sorted before the body).
    ```
    this is a KV secret
    where: the first line is the password
    and: the keys are separated from their value by :

    and maybe we have a body text
    below it
    ```
    will be parsed into (with `safecontent` enabled):
    ```
    and: the keys are separated from their value by :
    where: the first line is the password

    and maybe we have a body text
    below it
    ```


 - the YAML type, which parses everything after a `---` separator line as a YAML mapping. Any free-form body text must appear **before** `---`; placing non-YAML lines after `---` causes YAML parsing to fail and fall back to the key-value (AKV) parser.
    ```
    s3cret
    optional body text before the separator
    ---
    invoice: 0123
    date   : 2001-01-23
    bill-to: &id001
        given  : Bob
        family : Doe
    ship-to: *id001
    ```
   will be parsed into (with `safecontent` enabled):
   ```
    bill-to: map[family:Doe given:Bob]
    date: 2001-01-23 00:00:00 +0000 UTC
    invoice: 83
    ship-to: map[family:Doe given:Bob]
    optional body text before the separator
    ```
   Note how `0123` (or `0o123`) is interpreted as octal for 83. If you want to store a string made of digits such as a numerical
   username, it should be enclosed in string delimiters: `username: "0123"` will always be parsed as the string `0123`
   and not as octal.

By default, `safecontent` will remove the first line (the password), every line starting with `otpauth://` in the body, and every key-value or YAML field whose key is one of the following: `hotp`, `otpauth`, `passkey`, `password`, `totp`. The `show.hidden-keys` configuration option can add further keys to this list.

Both the key-value and the YAML format support so-called "unsafe-keys", which is a key-value that allows you to specify keys that should be hidden when using `gopass show` with `gopass config show.safecontent` set to true.
E.g:
```
supersecret
---
age: 27
secret: The rabbit outran the tortoise
name: John Smith
unsafe-keys: age,secret
```
will display (with safecontent enabled):
```
age: *****
name: John Smith
secret: *****
unsafe-keys: age,secret
```
unless it is called with `gopass show -f` (or `-u`), which displays all hidden unsafe content including the password, or `gopass show -n`, which disables parsing entirely (including YAML, key-value, and safecontent redaction).

You can read more about secrets formats in its [documentation](../secrets.md).

Notice that `--noparsing` disables parsing for a single invocation, effectively
handling the secret as a plain (unparsed) secret. There is no configuration
option to disable parsing globally.
