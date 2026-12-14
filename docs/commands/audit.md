# `audit` command

The `audit` command will decrypt all secrets and scan for weak passwords or other common flaws.

## Synopsis

```bash
gopass audit [filter]
gopass audit --full
gopass audit --format html --output-file report.html
```

- Audit all secrets, including those in mounted stores: `gopass audit`
- Audit only the secrets below a folder: `gopass audit path/to/folder`. The filter
  must be an existing folder, not a secret or a partial name.

## Flags

| Flag                  | Aliases    | Description |
|-----------------------|------------|-------------|
| `--expiry-days value` |            | Check `expire` metadata and warn about secrets that are expired or expire within this many days. See [Explicit token expiry](#explicit-token-expiry). |
| `--format value`      |            | Output format: `text`, `csv`, `html` or `json` (default: `text`). Unknown values fall back to `text`. |
| `--output-file value` | `-o value` | File to write a `csv`, `html` or `json` report to. The format's extension is appended if missing. Without it the report goes to a randomly named file in the temporary directory. Not used by `text`. |
| `--template value`    |            | Go template file used to render the `html` report instead of the built-in one. The built-in template is used if the file does not exist. The file is parsed with `html/template`, which escapes secret names and messages for HTML. |
| `--full`              |            | Print the findings of every audited secret (default: false). Only used by `text`. |
| `--summary`           |            | Print the summary of the secrets with issues per analyzer (default: true). Only used by `text`. Use `--full --summary=false` to print only the findings per secret. |

In a `csv` report, a secret name or message that starts with `=`, `+`, `-` or
`@` gets a leading single quote, so that a spreadsheet reads the cell as text.

## Explicit token expiry

Expiry checks are **opt-in**. `gopass audit --expiry-days 30` checks the `expire`
metadata of each included secret and warns about expired entries or entries
expiring within the next 30 days. `--expiry-days 0` checks only expired entries;
negative or excessively large windows are rejected. Without this flag, existing
audit behavior is unchanged. Missing expiry metadata is not an expiry finding.
Invalid or empty dates are reported rather than silently ignored.

Use the expiry supplied by the token provider, as either `YYYY-MM-DD` (midnight
UTC at the beginning of that date) or RFC3339, for example
`2027-01-31T12:00:00Z`. A token expires at that instant, including the boundary.
Gopass does not infer expiry from the age of the file or an authentication error,
contact providers, or automatically refresh OAuth tokens.
The audit prints warnings without prompting. To request a replacement while
reading an expired entry, use the opt-in
[`show --renew-expired`](show.md#opt-in-expired-token-renewal) command.

To record an expiry, on Ubuntu or Windows:

```sh
gopass insert services/example expire
# Enter the provider's expiry timestamp at the prompt.
gopass audit --expiry-days 30 --full
```

When an expiry warning appears, obtain a replacement from the provider's
token-management page. Update the existing entry using:

```sh
gopass insert services/example
# Confirm overwrite, then enter the new token twice. Terminal echo is disabled.
gopass insert services/example expire
# Enter the new expiry from the provider.
gopass audit --expiry-days 30 --full
```

Do not pass the token on the command line, enable `--echo`, or log it.
Check each command's exit status: a failed write is not successful renewal.
Replacing the password preserves other metadata; the old expiry remains until
explicitly updated. A renewed token with a sufficiently distant expiry clears
the expiry finding; independent strength/duplicate findings may still remain.
These operations do not require deleting the old entry first.

Expiry findings use the existing text, JSON, CSV and HTML reports without
including token values. Text reports return the existing issue-detected exit
code. File formats keep their existing success-on-report-write behavior; inspect
their findings rather than treating exit code 0 as a clean audit.

### Testing expiry and renewal

With the repository's Go toolchain and test dependencies installed:

```sh
go test -race ./internal/audit ./internal/action -run TestAudit -count=1
go test ./internal/action -run TestShowRenewExpired -count=1
make test-integration
```

The focused tests cover missing/invalid expiry metadata, UTC and timezone
boundaries, the inclusive warning window, opt-in behavior, and hidden repeated
token input. `TestAuditTokenExpiry` uses an isolated encrypted GPG store and
synthetic tokens to verify that replacing a token does not renew its expiry
until the metadata is updated. No provider calls or real tokens are needed.
On Linux, `TestShowRenewExpiredTerminal` uses a real pseudo-terminal and GPG
store to check hidden repeated input, successful renewal, and rejection of
an already-expired replacement without changing the stored token.
The integration suite requires GnuPG and Git; on Ubuntu 24.04 these are the
`gnupg` and `git` packages. Windows users can run the Go tests with the same
dependencies or use Ubuntu 24.04 under Docker/WSL for the Makefile commands.

## Excludes

You can exclude certain secrets from the audit by adding a `.gopass-audit-ignore` file to the root of the store. Each mounted store is checked against its own file. The file should contain a list of RE2 patterns to exclude, one per line. For example:

```bash
# Lines starting with # are ignored. Trailing comments are not supported.
# Exclude all secrets in the pin folder.
# Note: These are RE2, not Glob patterns!
pin/.*
# Literal matches are also valid RE2 patterns
test_folder/ignore_this
# Gopass internally uses forward slashes as path separators, even on Windows. So no need to escape backslashes.
```

## Symlinks

Secrets that are symlinks to another secret (e.g. created with `gopass link`) are skipped. Only the secret they point to is audited, so a link and its target are not reported as duplicates.

## Exit codes

| Code | Meaning |
| -----: | --------- |
| 0 | No issues found |
| 1 | Audit run itself failed |
| 13 | Store contents could not be listed |
| 14 | One or more weak passwords or issues detected |
| 18 | Report file could not be written |

See [docs/exit-codes.md](../exit-codes.md) for the full table.

## Password strength backends

| Backend                                         | Description                                                            |
|-------------------------------------------------|------------------------------------------------------------------------|
| [`crunchy`](https://github.com/muesli/crunchy)  | Crunchy password strength checker                                      |
| `name`                                          | Checks if password equals the name of the secret                       |
