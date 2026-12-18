# A-19: Desktop GUI and Mobile App multi-repository architecture

**Status:** accepted  
**Source:** Core architectural foundation for official gopass Desktop GUI (`gopass-gui`) and Mobile Apps (`gopass-mobile` for Android and iOS) while preserving `gopasspw/gopass` as a 100% `CGO_ENABLED=0`, zero-GUI-dependency CLI and Go library.

---

## Background

`gopass` has historically been a terminal-first CLI password manager with external integrations (`gopass-jsonapi`, `gopassbridge`, `git-credential-gopass`, `gopass-hibp`) consuming `pkg/gopass/api`. Two major end-user gaps remained:

1. **Desktop GUI:** Users on Linux, macOS, and Windows who want a native graphical vault browser, quick-search picker, TOTP countdown, conflict resolver, and recipient review UI without relying solely on a terminal.
2. **Mobile Apps (Android & iOS):** Users who want full read/write multi-mount access to existing `.age` and `.gpg` password stores on phones and tablets, including native OS Autofill, OS Passkey Credential Providers, hardware biometric key custody, and reproducible 100% FOSS builds (F-Droid on Android; App Store / TestFlight on iOS).

Adding GUI toolkits, OpenGL/CGo bindings, Gradle/Android SDK trees, or Xcode/SwiftUI projects directly into `gopasspw/gopass` would break `CGO_ENABLED=0` cross-compilation, inflate dependency and license review surfaces, slow CLI CI, and create module dependency cycles of the kind resolved in [ADR A-16](A-16-break-gopass-hibp-cycle.md).

---

## Decision

Adopt a **strictly acyclic, three-repository architecture** under the `gopasspw` organization, anchored on an expanded, strictly additive pure-Go core in `gopasspw/gopass`:

1. **Strictly acyclic repository topology:**
   - **Repo 1 — `gopasspw/gopass` (Core CLI & Go library):** Remains 100% `CGO_ENABLED=0` with zero GUI, WebView, CGo, or mobile dependencies. Imports neither `gopass-gui` nor `gopass-mobile`. Provides an optional thin `gopass gui` subcommand (`internal/action/gui.go`) that resolves and executes `gopass-gui` solely via `exec.LookPath` with an explicit validated argument slice.
   - **Repo 2 — `gopasspw/gopass-gui` (Desktop GUI):** 100% Go desktop application built with **Fyne** (`BSD-3-Clause`, Linux/macOS/Windows), importing `github.com/gopasspw/gopass/pkg/...` one-way. Runs the vault core in-process (zero new IPC sockets or network listeners), reuses existing `gpg-agent` / `age-agent`, delegates secret copying to `pkg/clipboard`, and intentionally omits OS keystroke auto-type (browser autofill stays in `gopassbridge` / `gopass-jsonapi`).
   - **Repo 3 — `gopasspw/gopass-mobile` (Android & iOS):** Compiles a narrow JSON-DTO Go core bridge over `github.com/gopasspw/gopass/pkg/...` via `gomobile bind` into `GopassCore.aar` (Android) and `GopassCore.xcframework` (iOS), paired with thin native **Kotlin / Jetpack Compose** (Android, 100% FOSS with zero GMS/MLKit/Firebase) and **Swift / SwiftUI** (iOS, Host App + `ASCredentialProviderViewController` App Group extension in a 24 MiB `GOMEMLIMIT` mode) shells.

2. **Shared pure-Go core foundation in `gopasspw/gopass` (Phase 0, zero new external dependencies):**
   - **Dual pure-Go cryptography:** Existing pure-Go `age` plus the pure-Go `openpgp` backend ([ADR A-18](A-18-pure-go-openpgp-backend.md)) so existing `.gpg` and `.age` stores both work on mobile and `gpg`-less hosts with identical `recipients.check` `v2:` pins and [ADR A-13](A-13-expired-gpg-key-handling.md) key-validity invariants.
   - **Pluggable host seams:**
     - `pkg/appdir.SetBaseDirs` (mutex-guarded sandbox directory override avoiding racy `os.Setenv` in mobile sandboxes and iOS App Groups).
     - `pkg/clipboard` pluggable `UnclipStrategy` so non-CLI host binaries such as `gopass-gui` do not rely on CLI `unclip` self-execution.
     - `internal/backend/storage/gogit` context-injected `TransportProvider` with persisted `<configDir>/ssh_known_hosts` TOFU, hard-fail on host-key mismatch (never `ssh.InsecureIgnoreHostKey`), immediate key buffer zeroing, and optional shallow clone (`Depth: 1`).
     - `internal/backend/crypto/age` context-injected `IdentityProvider` skipping desktop agent autostart, `~/.ssh` scanning, and `age-plugin-*` subprocesses on mobile.
     - `internal/backend/crypto/gpg/openpgp` `OpenPGPKeyProvider` and `ExternalDecrypter` (Phase 2 smartcard) seams.
   - **Additive public API expansion ([ADR A-12](A-12-pkg-api-stability.md)):** Keep `pkg/gopass.Store` and `api.New(ctx)` 100% backward compatible; add `api.NewWithOptions`, fail-closed `HostCallbacks`, `Sync`/`SyncMount`, `Revisions`/`ListRevisions`, mount/tree/search/conflict/recipient/TOFU-ack/OTP/`pwgen`/audit/policy/passkey APIs, iOS `clientDataHash` helpers in `pkg/passkey`, and offline pairing in `pkg/pair` ([ADR A-20](A-20-offline-qr-device-pairing.md)).

3. **Threat model extensions (`docs/security.md`):**
   - Extend gopass's threat model with **TB-5** (Mobile Device Sandbox, Hardware Keystore wrapping for `age`/`openpgp`/Git credentials, backup exclusion, `FLAG_SECURE` / iOS privacy cover, sensitive/local-only expiring clipboard) and **TB-6** (Mobile Autofill, OS Passkey origin/APK-hash binding, local `age`-encrypted metadata-only `domain-index.age`, opt-in QuickType).
   - Preserve **TB-1** across all UIs by using native toolkits (zero HTML/JS/WebView rendering surface), passing all untrusted repository strings through `out.Untrusted` / `out.UntrustedText` + `out.Truncated`, surfacing explicit security confirmation modals with no silent bypass, and enforcing monotonic per-store protections (`core.readonly`, `show.safecontent`, `show.hidden-keys`, `recipients.check`).

---

## Options Considered

### Option A — Monorepo containing CLI, Desktop GUI, Android, and iOS
Rejected. Breaks `CGO_ENABLED=0` guarantees for the core repository, drags OpenGL/Fyne/Gradle/Xcode toolchains into CLI contributor and packager workflows, complicates F-Droid source cloning, and couples release cadences across unrelated ecosystems.

### Option B — Electron, Tauri, or WebView-based Desktop GUI
Rejected. Introduces an HTML/JavaScript/DOM rendering engine (opening XSS attack surfaces against untrusted TB-1 repository content), adds Node/npm supply-chain complexity, and bloats binaries and memory usage compared to a pure-Go native toolkit.

### Option C — Cross-platform Flutter or React Native mobile app
Rejected. Weakens native integration with iOS `ASCredentialProviderViewController` (strict ~30 MiB RSS extension ceiling) and Android `AutofillService` / `CredentialProviderService`, adds a third runtime/language toolchain alongside Go, and complicates bit-for-bit reproducible F-Droid builds.

### Option D (chosen) — Strictly acyclic 3-repo topology (`gopass` + Fyne `gopass-gui` + `gomobile`/Compose/SwiftUI `gopass-mobile`)
Chosen. Preserves `gopass` as a clean `CGO_ENABLED=0` Go library and CLI with zero new dependencies, eliminates WebView/JS attack surface on desktop, shares 100% of vault/crypto/sync/passkey/pairing logic in Go across all platforms, and delivers first-class native OS Autofill, Passkeys, and hardware keystore integration on mobile.

---

## Known Limitations

- **Cross-repo coordination:** Breaking changes in `pkg/` remain governed by [ADR A-12](A-12-pkg-api-stability.md) (`PKG-BREAK:` deprecation policy). Sibling repositories pin tagged `gopass` releases in CI and use local `go.work` workspaces during co-development.
- **`gomobile` toolchain sensitivity:** `gopass-mobile` depends on `golang.org/x/mobile` compatibility with the pinned Go version; if a future Go release regresses `gomobile bind`, the narrow JSON-DTO bridge boundary allows falling back to a thin `-buildmode=c-archive`/`c-shared` CGo shim without changing Android or iOS app logic.
- **Mobile hardware security keys:** Direct NFC/USB-C CCID APDU support for YubiKey PIV and OpenPGP smartcards is deferred to a post-v1.1 phase using the decrypter seams already established in Phase 0.

---

## Consequences

- `gopasspw/gopass` keeps its minimal dependency graph, `CGO_ENABLED=0` static cross-compilation, and OpenBSD `pledge` promises completely intact.
- Both desktop GUI and mobile clients inherit identical recipient pinning (`v2:`), ADR A-13 key validation, TB-1 monotonic policies, conflict resolution, OTP, and WebAuthn passkey logic from one audited Go codebase.
- Companion releases (`gopass-gui`, `gopass-mobile`) can ship on independent cadences and distribution channels (Flatpak/Homebrew/winget, F-Droid/Google Play, TestFlight/App Store) with strictly one-way dependencies on `gopass`.
