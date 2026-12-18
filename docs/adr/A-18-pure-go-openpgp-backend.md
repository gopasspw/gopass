# A-18: Pure-Go OpenPGP crypto backend as an opt-in alternative and fallback to `gpgcli`

**Status:** partially implemented — keyring, ADR A-13 validation, and pluggable custody/smartcard seams shipped; `Encrypt`/`Decrypt`, `RecipientIDs`, registry auto-fallback, and cross-backend tests follow in the next step  
**Source:** Desktop GUI and Mobile App core foundation — enables full read/write support for existing `.gpg` password stores on iOS, Android, Windows without Gpg4win, and minimal containers while keeping `gopass` 100% `CGO_ENABLED=0` with zero new external dependencies.

---

## Background

`gpgcli` (`internal/backend/crypto/gpg/cli/`) is gopass's default OpenPGP crypto backend. It shells out to an external `gpg` binary (and `gpg-agent` / `gpgconf`) for keyring listing, key import/export, key generation, encryption, decryption, and packet inspection.

That design buys full fidelity with a user's desktop GnuPG installation — smartcards, `gpg-agent` caching, pinentry integration, and custom `gpg.conf` options — at the cost of a hard runtime dependency on an external `gpg` binary. On iOS and Android (where spawning external binaries is disallowed or requires third-party apps such as OpenKeychain) and on desktop machines without GnuPG installed, `.gpg`-encrypted stores cannot be opened at all.

[ADR A-17](A-17-pure-go-git-backend.md) established gopass's architectural pattern for pure-Go backends: keep the CLI backend as the desktop default, introduce a pure-Go sibling backend behind the existing `backend.*` interface with zero CGo, and automatically fall back to it when the external binary is absent.

Importantly, `github.com/ProtonMail/go-crypto` (the actively maintained OpenPGP library used by Proton Mail and `go-git`) is **already a direct dependency in `go.mod`**. Building a pure-Go OpenPGP backend on top of `github.com/ProtonMail/go-crypto/openpgp` adds **zero new external dependencies** and preserves `CGO_ENABLED=0` across all platforms.

---

## Decision

Add a new, additive crypto backend package `internal/backend/crypto/gpg/openpgp` implementing `backend.Crypto` (and the optional keyring interfaces discovered by `internal/store/leaf`) using `github.com/ProtonMail/go-crypto/openpgp`, while keeping `internal/backend/crypto/gpg/cli` unchanged as the default desktop backend.

Concretely:

1. **Format and `recipients.check` `v2:` pin parity:**
   - Return `Name() == "gpg"`, `Ext() == "gpg"`, `IDFile() == ".gpg-id"`, and `NeedsPublicKeyImport() == true`.
   - Because `internal/store/leaf.recipientsPin` binds `crypto.Name()`, relative ID-file path, and normalized recipient content into its `v2:` SHA-256 digest, returning `"gpg"` guarantees identical `v2:` pins between `gpgcli` and `openpgp` (preventing cross-backend downgrade swaps while keeping pins seamlessly portable across desktop and mobile).
2. **Registration, selection, and auto-fallback (wired in follow-up step):**
   - Register `backend.OpenPGP` (`"openpgp"`) in `backend.CryptoRegistry` with `Priority() == 2` (lower priority / tried after `GPGCLI` at `Priority() == 1`).
   - Mirror `backend.ResolveStorageBackend` with `backend.ResolveCryptoBackend`: when `gpg` is present on `PATH`, `GPGCLI` remains the auto-detected default; when `gpg` is absent or when explicitly selected (`--crypto openpgp`, user-only `crypto.backend = openpgp`, or `GOPASS_GPG_BACKEND=openpgp`), `OpenPGP` is selected.
3. **Atomic local keyring & pluggable private-key custody:**
   - **Public keyring:** `<configDir>/openpgp/pubring.gpg`, persisted atomically with `0o600` permissions inside a `0o700` directory via `pkg/fsutil.WritePrivateFile` (refusing symlinks on both directory and file). Stores public key packets only; `pubEntities` never retains pointers to private key material.
   - **Private keys (pluggable seam):**
     - When an `OpenPGPKeyProvider` is injected via context (`WithKeyProvider`) or `Config.KeyProvider` (e.g., mobile host wrapping private keys in iOS Secure Enclave / Android StrongBox), private keys are fetched on demand from the provider and local `secring.gpg` is never read or written.
     - When no provider is configured (desktop fallback without `gpg`), private keys live in passphrase-encrypted `<configDir>/openpgp/secring.gpg` (`0o600`, atomic via `fsutil.WritePrivateFile`), unlocked via `PassphrasePrompter`.
   - **`Lock()` hygiene:** `OpenPGP.Lock()` zeroes accessible private scalar/key buffers (`rsa`, `ecdsa`, `ecdh`, `eddsa`, `x25519`, `x448`, `ed25519`, `ed448`), drops cached secret entities, and invokes `OpenPGPKeyProvider.Lock()`.
   - **Smartcard / external decrypter seam:** `ExternalDecrypter` (`WithExternalDecrypter`) exposes `DecryptSessionKey(ctx, SessionKeyRequest) (*SessionKeyResult, error)` carrying the serialized PKESK packet so future NFC/USB OpenPGP smartcard transports plug in cleanly without rewriting OpenPGP message parsing.
4. **Mandatory ADR A-13 & TB-1/TB-3 security invariants:**
   - **Unconditional key validity:** Before encryption and in `ListRecipients`/`FindRecipients`, strictly validate primary keys and encryption subkeys via `SelectEncryptionKey` and `entityToGPGKey`. Expired, future-dated, revoked (primary, subkey, or all v4 identities), disabled/deactivated, missing-self-signature, weak (RSA/ElGamal < 2048 bits), and non-encrypting (`!(FlagEncryptCommunications || FlagEncryptStorage)` or non-encrypting algorithm) keys are **always rejected**, even under `gpg.always-trust = true`.
   - **Trust parity:** Under `gpg.always-trust = false`, only own secret keys (`"u"`) and public keys carrying a verified certification signature from an own key (`"f"`) are accepted; uncertified keys (`"-"`) are rejected.
   - **Bounded single-key `.public-keys/` import verification:** `parseSinglePublicKey` and `VerifyPublicKey` enforce a 512 KiB size cap (`MaxKeySize`), a 256-packet ceiling (`MaxKeyPackets`, counted directly via `packet.Read` so Marker/Trust/Padding/unknown packets cannot bypass the bound), bounded subkey/UID counts, single-entity structure (rejecting multi-key blobs and multi-block armor), public-only packets (rejecting private keys even if disguised inside `PGP PUBLIC KEY BLOCK` armor), and exact recipient fingerprint/subkey/identity matching.
   - **Monotonic revocation preservation:** Updating an existing public key in `pubring.gpg` preserves any already-known key or subkey revocation signatures so re-importing an older key blob from `.public-keys/` can never strip a revocation.
   - **Modern compact device keys:** `GenerateIdentity` generates v4 Curve25519 keypairs (EdDSA primary + ECDH Curve25519 encryption subkey) compatible with GnuPG 2.2+ and `go-crypto`, rejecting control characters and OpenPGP UID delimiter injection.
5. **Cross-backend interoperability & fuzzing (wired in follow-up step):**
   - Maintain a `crossbackend_test.go` suite verifying `gpgcli` encrypt ↔ `openpgp` decrypt, `openpgp` encrypt ↔ `gpgcli` decrypt, `v2:` pin equality, and ADR A-13 expired/revoked rejection parity, alongside native Go fuzz targets for untrusted armor/packet inputs.

---

## Options Considered

### Option A — Require `age` only on mobile and GUI
Rejected. A large fraction of existing gopass users and teams maintain `.gpg` stores; forcing a full store migration to `age` before adopting mobile or `gpg`-less desktops creates an unacceptable adoption barrier.

### Option B — Bind GPGME or `libgcrypt` via CGo
Rejected. Introduces CGo and native C library dependencies, breaking static cross-compilation (`CGO_ENABLED=0`), complicating mobile builds, and adding C memory-safety attack surface.

### Option C — Delegate to external mobile apps (e.g. OpenKeychain on Android)
Rejected. No equivalent exists on iOS (especially inside Credential Provider extensions with a ~30 MiB RSS limit), and Android's OpenKeychain is largely unmaintained and adds fragile IPC and UX friction.

### Option D (chosen) — Pure-Go `github.com/ProtonMail/go-crypto/openpgp` behind `backend.Crypto`
Chosen. Pure Go (`CGO_ENABLED=0`), already in `go.mod` under BSD-3-Clause, actively maintained, supports RSA/ECC/Curve25519/v4/v6 OpenPGP, and plugs cleanly into gopass's existing `CryptoRegistry` and `store/leaf` interfaces.

---

## Known Limitations

- **GnuPG trustdb & `gpg-agent`:** The pure-Go backend does not read GnuPG's proprietary `trustdb.gpg`, `kbx` keybox files, or `gpg-agent` sockets. Desktop users with existing GnuPG setups continue using `gpgcli` by default.
- **S2K GNU dummy / hardware smartcard stubs:** Private keys containing GNU dummy S2K extensions (smartcard stubs) cannot be decrypted in software; they require either a dedicated device key or an injected `ExternalDecrypter` smartcard transport.
- **No Web-of-Trust transitive graph:** When `gpg.always-trust = false`, trust is evaluated directly against own keys (`"u"`) and direct certifications made by own keys (`"f"`), not multi-hop Web-of-Trust chains.

---

## Consequences

- Existing `.gpg` stores gain a zero-CGo, zero-new-dependency path on mobile platforms and `gpg`-less desktop hosts without regressing `gpgcli`.
- `recipients.check` `v2:` hashes remain identical across `gpgcli` and `openpgp`.
- ADR A-13 key-validity invariants and TB-1 `.public-keys/` verification apply uniformly across both OpenPGP implementations.
