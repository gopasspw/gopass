# A-20: Offline one-way QR device pairing (`gopass pair` and `pkg/pair`)

**Status:** implemented  
**Source:** Mobile onboarding foundation for `gopass-mobile` and `gopass-gui` — enables zero-network, zero-desktop-camera onboarding across `.age`, `.gpg`, and mixed multi-mount password stores.

---

## Background

Onboarding a mobile device to an existing multi-mount gopass installation manually is error-prone: users must generate dedicated mobile keys (`age` and optionally OpenPGP), transfer public keys to desktop, authorize them on each selected mount, re-encrypt and push, copy every mount's Git remote URL, configure Git credentials and SSH host-key pins, copy `recipients.check` `v2:` hash pins, and import `.public-keys/` blobs.

Naive pairing protocols introduce significant security or usability regressions:

- **LAN TCP/mDNS pairing** opens listening network ports on the desktop, fails across isolated guest/corporate Wi-Fi or VPNs, and conflicts with gopass's OpenBSD `pledge` posture (which intentionally excludes `inet`/`dns`).
- **Cloud relay servers** introduce third-party infrastructure, metadata leakage, availability risk, and active-MITM attack surface.
- **Bidirectional desktop-camera QR flows** fail on headless desktops, servers, and workstations without a webcam.
- **Exporting desktop master private keys** prevents independent revocation if a phone is lost or stolen.

---

## Decision

Implement an **offline, zero-network, zero-desktop-camera, one-way Desktop → Phone pairing protocol** (`gopass-pair-v1`) in a pure-Go public package [`pkg/pair`](../../pkg/pair/doc.go), compact Unicode half-block terminal QR rendering in [`pkg/qrcon`](../../pkg/qrcon/qrcon.go) (`CompactQRCode`), and the [`gopass pair`](../../internal/action/pair.go) CLI command — using **zero new external dependencies** (`filippo.io/age`, `ProtonMail/go-crypto/openpgp`, `golang.org/x/crypto/ssh`, `skip2/go-qrcode`).

### 1. Two Complementary Pairing Modes (Both Strictly 1-Way Desktop → Phone QR or `0o600` File)

- **Mode A (default — desktop-provisioned ephemeral keys, `gopass-pair-provision-v1`):**
  1. Desktop generates fresh, dedicated, revocable mobile keypair(s) **in RAM only** (never written to desktop disk and **never** exporting desktop primary private keys): always an X25519 `age` keypair, plus a compact Curve25519 OpenPGP keypair when any selected mount uses `gpg`/`openpgp`, and an optional dedicated Ed25519 SSH deploy key (whose OpenSSH public key is printed to stderr for Git host registration).
  2. Desktop displays the sanitized device name, generated mobile public keys, and selected mounts to stderr, then requires **explicit interactive confirmation** (never bypassed by `--yes`) before mutating any mount or keyring.
  3. Desktop prompts (hidden, confirmed) for a **one-time transfer passphrase** (defeating shoulder-surfing and screenshots of the displayed QR code), adds the mobile public key(s) as recipients on selected mounts, collects updated `v2:` recipient hash pins (`RecipientPinStatuses`), SSH host-key SHA-256 fingerprints from local `known_hosts`, and `.public-keys/` blobs.
  4. `pkg/pair.SealProvisionBundle` validates, gzip-compresses, and seals the payload with `filippo.io/age` scrypt (`age.NewScryptRecipient`, bounded work factor `Min=14`, `Default=15`, `Max=18`).
  5. Desktop renders compact 1-way QR frame(s) (or writes a `0o600` file via `fsutil.WritePrivateFile` when `--out` is set) and **zeroes all ephemeral private keys, OpenPGP scalars, and passphrase buffers in RAM** on exit via `defer`.

- **Mode B (opt-in high-assurance — device-generated keys, `gopass pair --request <uri-or-file>`):**
  1. The mobile device generates its keys locally inside Secure Enclave / StrongBox so mobile private keys never touch desktop RAM, and exports a compact `gopass-pair-req://...` URI or `.gopass-pair-req` JSON file (`gopass-pair-req-v1`) containing only public keys (`age_recipient`, optional `openpgp_fingerprint`/`openpgp_pubkey_b64`, optional `ssh_pubkey`) and a 16-byte random session `nonce`.
  2. Desktop parses and validates the request (`pkg/pair.ParsePairRequest`), verifies any supplied OpenPGP public key blob against `openpgp_fingerprint` before prompting, displays sanitized device details (`out.Untrusted`), requires **explicit interactive confirmation** (never bypassed by `--yes`), and adds the device's public key(s) to selected mounts.
  3. `pkg/pair.SealPairResponse` seals a **keyless** `PairResponse` (`gopass-pair-res-v1`) echoing `nonce` strictly to `req.AgeRecipient` via `filippo.io/age` X25519 (no transfer passphrase needed) and emits 1-way QR frame(s) or a `0o600` file.
  4. On open, the mobile device verifies `resp.Nonce` against its active session nonce in constant time (`subtle.ConstantTimeCompare`) and verifies `now < expires_at`.

### 2. Chunked QR Framing & Compact Terminal Rendering

- Large sealed payloads are encoded with pure-Go **RFC 9285 Base45** (alphanumeric QR mode for ~33% denser QR codes than Base64) and split deterministically on 3-character boundaries into `GP1:<idx>/<total>:<base45>` frames via `pair.SplitFrames`, reassembled out of order and duplicate-tolerantly via thread-safe `pair.FrameAssembler`.
- `qrcon.CompactQRCode` renders QR codes using Unicode half-block runes (`█`, `▀`, `▄`, ` `) at one quarter the terminal area of `qrcon.QRCode`, so default 111-character `GP1` frames fit cleanly inside an 80×24 terminal. `--no-qr` prints raw `GP1:...` frames to stdout; `--out <file.age>` writes raw ciphertext atomically at mode `0o600` (refusing symlinks).

### 3. Mandatory TB-1 / TB-3 / TB-4 Security Invariants

- **Never export desktop master private keys:** Revoking a lost phone is always a single `gopass recipients rm <device-key>` without rotating desktop keys.
- **Non-bypassable confirmations & read-only enforcement:** `gopass pair` strips `AlwaysYes` (`--yes`) and requires interactive confirmation on every recipient mutation, and refuses any selected mount with `core.readonly = true` (honoring monotonic store configs via `config.UserOrStoreBool`).
- **Hard input bounds & fuzzing (`pkg/pair/fuzz_test.go`):** 64 KiB wire payload cap (`MaxPayloadBytes`), 256 KiB bounded gunzip decompression cap (`MaxUncompressedBytes`, single-stream, decompression-bomb defense), 16 KiB Mode B request cap (`MaxRequestURILen`), max 64 QR frames (`MaxFrames`), max 32 mounts (`MaxMounts`), strict JSON decoding (`DisallowUnknownFields` + trailing-token rejection), short TTL (`DefaultTTL = 10m`, `MaxTTL = 24h`), future clock-skew cap (`MaxClockSkew = 5m`), strict allowlisting of HTTPS/SSH remote URLs (rejecting `http://`, `file://`, `ext::`, local paths, embedded passwords) and `age`/`gpg`/`openpgp` backends (rejecting `plain`), canonical `v2:<64-hex>` recipient pins, canonical `SHA256:` SSH host fingerprints, and strict rejection of C0/C1 control characters and Unicode Bidi overrides.
- **No secret leakage:** `ProvisionBundle`, `PairResponse`, and `MountConfig` implement `SafeStr()` and `String()` returning redacted summaries, and `Zero()` overwriting sensitive byte slices in-place. Diagnostics go to stderr (`out.ToStderr`); primary QR/frame output goes to stdout.

---

## Options Considered

### Option A — Local Wi-Fi / LAN TCP + mDNS pairing (PAKE over LAN)
Rejected. Opens a listening socket on the desktop (violating OpenBSD `pledge` without `inet` and complicating firewalls/VPNs/AP-isolation) while offering no meaningful UX improvement over 1-way QR scanning.

### Option B — Cloud relay / rendezvous server
Rejected. Contradicts gopass's decentralized, zero-backend architecture and introduces hosting, privacy, metadata, and MITM risks.

### Option C — Bidirectional QR (phone displays QR → desktop webcam scans → desktop displays QR)
Rejected. Many desktop workstations, Linux towers, and remote SSH sessions have no webcam; Mode B already achieves full device-generated key custody without a desktop camera by letting the user paste/share a short `gopass-pair-req://` string or `.gopass-pair-req` file.

### Option D (chosen) — Pure offline 1-way QR / file protocol (`pkg/pair` + `gopass pair`) with Mode A default and Mode B opt-in
Chosen. Works everywhere (including SSH sessions and webcam-less desktops), opens zero network sockets, requires zero third-party services, supports both `.age` and `.gpg` mounts uniformly, and adds zero new external dependencies.

---

## Known Limitations

- **Payload size in terminal QR:** Very large multi-mount setups with many `.public-keys/` blobs can require denser QR frames; when `DefaultMaxFrameChars` would exceed `MaxFrames`, `gopass pair` widens the frame chunk size automatically and advises using `--out <file.age>`.
- **Go immutable strings:** While all key/passphrase byte slices and OpenPGP scalar fields are explicitly zeroed via `clear(...)` on exit, intermediate Go `string` values (such as those returned by `age.X25519Identity.String()` or `termio.AskForPassword`) remain subject to Go garbage collection semantics, consistent with `docs/security.md`.
- **Historical Git revisions:** As with all Git-backed recipient changes in gopass, removing a lost phone's key prevents access to newly written secrets only; secrets previously synced to that device should still be rotated.

---

## Consequences

- Mobile onboarding for `.age`, `.gpg`, and mixed multi-mount stores reduces to a single `gopass pair` invocation and camera scan with zero network exposure.
- `pkg/pair` is declared **best-effort stable** under [ADR A-12](A-12-pkg-api-stability.md) and shared cleanly across `gopass` CLI, `gopass-gui`, and `gopass-mobile`.
- Lost mobile devices can be revoked independently via `gopass recipients rm` without touching desktop primary keys.
