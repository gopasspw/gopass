# The gopass age agent protocol

This document specifies the protocol spoken by the gopass age agent over
its unix socket. It is the reference for client implementors, including
third-party agents and tools that talk to a running gopass.

The protocol is a line-oriented, strictly request-response text protocol:
the client sends one command per line, the agent answers with exactly one
response line and never speaks on its own.

## Transport and framing

- Transport is a unix domain socket (see [socket location](#socket-location-and-permissions)).
- One request line yields exactly one response line, terminated by `\n`.
- A connection may carry any number of commands sequentially; it ends on
  `quit`, on EOF, or when the client closes it. The official gopass client
  currently opens a fresh connection per command (with one exception: it
  fetches `status`, `lock-in` and `hello` over a single connection), but
  clients are free to reuse connections.
- The maximum request line length is agent-defined and advertised via the
  `maxline` token (16 MiB in the official agent). Clients MUST NOT exceed
  the advertised limit; legacy agents, which advertise nothing, accepted
  only 64 KiB. Response lines never exceed the scale of their payload
  (decrypt plaintext is never larger than its ciphertext).
- Binary payloads (ciphertext, plaintext) are encoded with standard,
  padded base64 (`base64.StdEncoding`) on a single line.

## Socket location and permissions

The socket path is resolved from the environment, in this order:

| Condition                           | Socket path                                                  |
| ----------------------------------- | ------------------------------------------------------------ |
| `GOPASS_HOMEDIR` set                | `$GOPASS_HOMEDIR/.run/gopass-age-agent.sock` (all platforms) |
| `XDG_RUNTIME_DIR` set (non-windows) | `$XDG_RUNTIME_DIR/gopass/gopass-age-agent.sock`              |
| neither set (non-windows)           | `~/.run/gopass/gopass-age-agent.sock`                        |
| neither set (windows)               | `%LOCALAPPDATA%\gopass\gopass-age-agent.sock`                |

The agent creates the socket directory with `0700` and the socket itself
with `0600`, owned by the running user. Clients MUST verify owner and
permissions before connecting (see the
[security documentation](../security.md)).

## Commands

Commands are the first whitespace-separated token of a line; everything
after the first space forms the argument list. Commands are
case-sensitive.

### `hello [client version]`

Capability negotiation. The response payload is the space-separated
capability token list; see [capability negotiation](#capability-negotiation)
below. The optional argument is a self-reported client version string
(e.g. `gopass/1.19.0`) and carries no semantics — agents ignore it beyond
diagnostics.

### `ping`

Liveness probe. Answers `OK`. Takes no arguments.

### `status`

Reports the lock state. Answers `OK` when unlocked and `OK locked` when
locked. Takes no arguments.

### `lock-in`

Reports the seconds remaining until the inactivity timer locks the agent.
Answers `OK <seconds>`, where a negative value means no auto-lock is
scheduled (the timer is disabled or the agent is already locked). Takes no
arguments.

This is a read-only query: it never arms, resets or disarms the timer, so
polling it cannot keep a session alive. It is a newer command; a legacy
agent answers `ERR unknown command`, which clients must treat as "countdown
unavailable" rather than an error.

### `identities <id> [<id> ...]`

Replaces the agent's in-memory identity set with the given age identity
strings (as produced by gopass: `AGE-SECRET-KEY-1...` private keys, plugin
identities and gopass's `identity|recipient` composite form). Identities
are separated by **spaces, not newlines** — a newline-separated send
misframes every identity after the first, which the agent then rejects as
an unknown command.

- Requires at least one argument, otherwise `ERR missing identities`.
- Unparseable identities yield `ERR failed to parse identities: ...` and
  leave the previous identity set untouched.
- Success answers `OK`.
- Sending identities while locked is allowed: they are stored, but
  decryption stays refused until `unlock`.

A lock that arrives while the client reads its identities, for example
during a passphrase prompt, does not stop this command. Clients should
use `load-identities` when the agent advertises it.

### `load-identities <timeout> <token> [<base64 identities>]`

Replaces the identity set, sets the inactivity timeout in seconds and
clears the locked flag in one step. `token` is the answer of a preceding
`session begin`. The agent refuses the load when the token is no longer
valid, so a lock that arrives while the client asks for a passphrase stays
in force. The list under [`session`](#session-subcommand-) names every
event that ends a token. The identities are age
identity strings separated by newlines, then base64-encoded; the argument
is omitted when the client only holds SSH identities, which follow through
`ssh-identity`. Unlike `session load`, no source is bound and the plain
`decrypt` command keeps working.

- Answers `OK` on success.
- Errors: `ERR invalid load-identities arguments`, `ERR invalid timeout`,
  `ERR failed to decode identities`, `ERR failed to parse identities: ...`,
  `ERR unlock invalidated by lock or reload` and `ERR agent is stopped`.
  A failed load changes no state and keeps a valid token valid: the client
  can correct the request and send it again with the same token.

### `decrypt <base64 ciphertext>`

Decrypts the ciphertext with the currently loaded identities. The
passphrase-protected keyring and all key material stay inside the agent
process; only the plaintext is returned.

- Requires exactly one argument, otherwise `ERR missing ciphertext`.
- Answers `OK <base64 plaintext>` on success.
- Errors: `ERR failed to decode ciphertext: ...` (not valid base64),
  `ERR agent is locked` (see [state model](#state-model)), and
  `ERR failed to decrypt: ...` (no matching identity or damaged input).

### `ssh-identity <base64 SSH private key>`

Appends an unencrypted OpenSSH private key (openssh-key-v1 format, base64)
to the agent's identity set. Unlike `identities` this **adds to** the
loaded identities instead of replacing them.

- Requires exactly one argument, otherwise `ERR missing SSH identity`.
- Errors: `ERR failed to decode SSH identity: ...` (not valid base64),
  `ERR failed to parse SSH identity: ...`, `ERR cannot add external SSH
identities to a keyring session` (a source-bound session is active),
  `ERR agent is locked`, and `ERR agent is stopped`.
- Success answers `OK`.

The command carries no unlock token. The agent refuses it while it is locked,
so a `lock` that arrives while the client asks for the passphrase of the key
keeps the key out. It does not tell which unlock the key belongs to: after
`lock` and a later unlock by any client, the agent accepts the key into the
identity set of that later unlock.

### `session <subcommand> [...]`

Optional source-bound session protocol, used by protected (hardware- or
passphrase-backed) keyrings. A session binds the loaded identities to a
client-supplied `source` string; while a session is active, the plain
`decrypt` command is refused (`ERR session decryption requires source`)
and `ssh-identity` cannot append identities. Subcommands:

- `session begin` — starts an unlock attempt, answers `OK <unlock token>`.
  Before it answers, the agent locks itself exactly as `lock` does: it clears
  the identity set and the source binding, sets the locked flag and stops the
  idle timer. The token of an earlier `begin` is no longer valid. The agent
  holds one token at a time.
- `session load <source> <timeout> <base64 identities>` — replaces the
  identity set bound to `source`; the timeout is in seconds.
- `session load-generation <source> <timeout> <token> <base64 identities>`
  — like `load`, but the token from a preceding `begin` must still be
  valid; the list after these subcommands names what ends it.
- `session decrypt <source> <base64 ciphertext>` — decrypts bound to
  `source`; answering with a mismatched source clears the session.

A token is valid until the first of these events, and never again after it:

- a `session begin`, which issues the next token;
- a `lock`, including the auto-lock timer;
- a successful `unlock` or `identities` command;
- any `session load`, whether or not the load then succeeds;
- a `session load-generation` that presents the token and has four
  arguments, whether or not the load then succeeds. One with another token
  or another number of arguments is refused and keeps the token;
- a `session decrypt` with a source and base64 ciphertext: no source is
  bound while a token is valid, so the agent clears its state as for a
  mismatched source;
- a successful `load-identities`. A token unlocks the agent once. A failed
  `load-identities` keeps the token.

Locking (including the auto-lock timer) also invalidates the session.

An agent that advertises `load-identities` MUST support `session begin` with
these effects, also when it offers no source-bound sessions: `begin` is the
only source of the token `load-identities` requires. Clients that do not use
protected keyrings can ignore the other subcommands.

### `lock`

Locks the agent: clears every cached identity from memory and sets the
locked flag. Answers `OK`. Takes no arguments.

### `unlock`

Clears the locked flag only. It does **not** restore identities — they
are wiped by `lock` — so a client must re-send `identities` before
decrypting again. Answers `OK`. Takes no arguments.

### `set-timeout <seconds>`

Sets the inactivity auto-lock timeout in seconds (see
[state model](#state-model)). `0` disables the timer. The gopass client
sends it before every `decrypt`, so a running agent follows a changed
`age.agent-timeout`. While the agent is locked the value is stored and
no timer starts.

- Requires exactly one integer argument, otherwise
  `ERR missing timeout` / `ERR failed to parse timeout: ...`.
- Answers `OK`.

### `quit`

Shuts the **entire agent** down. The agent answers `OK` before closing the
requesting connection. Other connections are closed without an unsolicited
response; clients should expect EOF or a connection error even if a command
was in progress. To end just one connection, close it instead of sending
`quit`. Takes no arguments.

`OK` acknowledges the request, not the completion of socket cleanup. For an
embedded agent, `ageagent.Serve` returns after cleanup. Cancelling its context
also stops the agent and closes all connections.

## State model

The agent keeps three pieces of state:

- an identity set, replaced wholesale by every successful `identities`
  or `load-identities` command and cleared by `lock`;
- a locked flag, set by `lock` (including the auto-lock timer) and
  cleared by `unlock` and `load-identities`. While locked, `decrypt` and
  `ssh-identity` are refused; `identities` still works;
- an optional idle timer. Every `decrypt` resets it; when it fires, the
  agent locks itself exactly as if `lock` had been sent. The `lock-in`
  command reports the time remaining on this timer
  without resetting it;
- an optional `source` binding established by the `session` subcommands:
  while set, only `session decrypt` can decrypt (see `session`).

A typical client session is: `hello` → `session begin` →
`load-identities` → `decrypt`\* → `lock`/`quit`. Against an agent that
does not advertise `load-identities` it is: `identities` → `unlock` →
`decrypt`\* → `lock`/`quit`.

## Capability negotiation

```text
> hello gopass/1.19.0
< OK decrypt identities load-identities lock lock-in ping quit session set-timeout ssh-identity status unlock maxline=16777216 version=1.19.0
```

- Tokens are space-separated on one response line, either bare (`decrypt`)
  or `key=value` (`maxline=16777216`). Clients MUST ignore tokens they do
  not recognize. When a token appears more than once, the first
  occurrence wins; redefinitions (including a bare token repeating a
  `key=value` one) MUST be ignored.
- _Provisional, pending resolution of the [open questions in
  #3624](https://github.com/gopasspw/gopass/issues/3624):_ the exact token
  grammar (`key[=value]`) and whether the client version argument is part
  of `hello`. If these change, new encodings are introduced additively per
  the immutability rule below.
- Forks and third-party implementations can add namespaced tokens
  (`something@example.com`), following the SSH agent extension convention
  of RFC 9987 §5.8.
- A pre-`hello` (legacy) agent answers `hello` with `ERR`; clients detect
  this by the error's existence alone (never by matching the error text)
  and keep the pre-hello behaviour.
- The `version=` token is diagnostics-only and must never be used to gate
  behaviour.

## Error handling

Every failure is a single line of the form `ERR <message>`. The message
text is a human-readable diagnostic and is **not** part of the protocol:
clients MUST decide by the presence of `ERR`, never by matching the
message text, which may change between releases. The gopass client
matches `agent is locked` and `no identities specified` today, which is
tracked as an open question in #3624.

## Protocol invariants

- An unrecognized command MUST yield a single-line `ERR`, MUST NOT change
  any state and MUST NOT terminate the connection.
- Command and token semantics are immutable: changed semantics are
  introduced under new names, existing ones are never redefined. In-place
  changes are only acceptable to fix behaviour that was already broken.
- Absence of a capability token means "assume legacy behaviour".

## Example session

```text
> hello
< OK decrypt identities load-identities lock lock-in ping quit session set-timeout ssh-identity status unlock maxline=16777216 version=1.19.0
> session begin
< OK <unlock token>
> load-identities 600 <unlock token> <base64 identities>
< OK
> decrypt <base64 ciphertext>
< OK <base64 plaintext>
> status
< OK
> lock-in
< OK 598
> lock
< OK
> decrypt <base64 ciphertext>
< ERR agent is locked
> quit
< OK
```
