<p align="center">
  <img src="build/branding/flitnix-logo-original.png" alt="Flitnix Logo" width="280">
</p>

<h1 align="center">Flitnix</h1>

<p align="center">
  <strong>Fast, private, local file transfer between your desktop and phone.</strong><br>
  No cloud relays by default. No accounts. No tracking. Pure local network speed.
  An optional self-hosted relay is available for remote transfers.
</p>

<p align="center">
  <a href="https://github.com/RobinMillford/flitnix/actions/workflows/ci.yml">
    <img src="https://github.com/RobinMillford/flitnix/actions/workflows/ci.yml/badge.svg" alt="CI Status">
  </a>
  <a href="https://github.com/RobinMillford/flitnix/releases">
    <img src="https://img.shields.io/github/v/release/RobinMillford/flitnix?cacheSeconds=300&color=0ea5e9" alt="Latest Release">
  </a>
  <a href="LICENSE">
    <img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue.svg" alt="License: AGPL-3.0-only">
  </a>
  <img src="https://img.shields.io/badge/go-1.27+-00ADD8?logo=go&logoColor=white" alt="Go Version">
  <img src="https://img.shields.io/badge/wails-v2-DF1E59?logo=wails&logoColor=white" alt="Wails v2">
  <img src="https://img.shields.io/badge/svelte-5-FF3E00?logo=svelte&logoColor=white" alt="Svelte 5">
</p>

---

## Overview

**Flitnix** is an offline-first desktop application that pairs with your smartphone browser via a local QR code. Send full-resolution photos, 4K videos, documents, or entire directories between your desktop and phone instantly over your local Wi-Fi or LAN—without installing any app on your mobile device.

Flitnix combines the performance and concurrency safety of Go with a modern Svelte 5 frontend and the native webview power of Wails v2.

---

## Key Features

Flitnix provides high-speed, private local file transfers between desktop computers and phones. Alongside the core sharing engine, it includes encrypted desktop and CLI transfers, an installable mobile web app with Share Sheet support, multi-recipient rooms, private expiring links, and optional trusted-device clipboard sync:

- **Encrypted Peer/CLI Transport & Opt-In Local HTTPS**:
  - Desktop-to-Desktop sharing always uses TLS 1.3 with Ed25519 host identity and TOFU pinning. `flitnix send` and `flitnix pair` upgrade opportunistically when the peer advertises TLS; the optional `RequireEncryptedTransport` setting makes those CLI commands refuse plaintext fallback. `flitnix known-hosts` manages local pins, and `flitnix serve` serves over plain LAN HTTP unless Local CA HTTPS is enabled. Opt-in Local CA HTTPS (`flitnix-<host>.local`) runs alongside zero-setup QR sharing.
- **Installable Mobile PWA & OS Share Target**:
  - Installable mobile shell (`/manifest.webmanifest`, `/sw.js`) and `POST /share-target` OS Share Sheet receiver over IndexedDB with explicit send confirmation.
- **Multi-Recipient Guest Drop Box Rooms**:
  - `upload_only`, `download_only`, and `two_way` modes extending Guest Drop Box with room-isolated host shared files/folders, bounded concurrent streaming downloads, and unchanged dual join + upload approval gates.
- **PIN Protection, Custom Expiry & Download Limits**:
  - Optional salted PIN access with brute-force lockouts, custom absolute expiration windows, and atomic one-time/download-limited links for personal sessions and guest rooms.
- **Opt-In Trusted Clipboard Sync**:
  - Disabled by default; ephemeral 64 KiB UTF-8 clipboard sync over authenticated trusted-device channels with echo suppression and sensitive/concealed OS item filtering.
- **Productivity, Media UX & Performance Tuning**:
  - **Media Previews & Gallery**: Safe image/video/audio/PDF/text thumbnails & desktop/mobile preview lightbox; async non-blocking preview generation with zero SVG/HTML execution.
  - **Duplicate & Conflict Policies**: Configurable `Keep Both` (default, zero overhead), `Skip Identical` (size + SHA-256 preflight), `Ask`, and opt-in `Overwrite`.
  - **Adaptive Concurrency & Queue Controls**: Bounded 1–4 parallel streams (`Auto` parallelizes small files and keeps `>=100 MiB` files sequential), Pause/Resume queue & items, Drag-to-Reorder, Prioritize Next, and a 3-worker mobile upload pool.
  - **Automatic Media Organization & Destination Profiles**: Direct-write `Flat` (default), `By Device`, `By Type`, or `By Date (YYYY-MM)` routing plus one-click destination profile switching.
  - **Bandwidth Limits & Scheduled Desktop Transfers**: Zero-overhead Unlimited default with configurable `5 MB/s`, `20 MB/s`, or custom rate limits and local persistent desktop-to-desktop scheduling.
  - **Cross-Platform File Manager Integration**: Windows Explorer multi-select + SendTo shortcut, a macOS Finder Quick Action that opens selected files through the app, and Linux Nautilus/Dolphin scripts, all coalesced safely into single batches.
- **Optional Advanced Capabilities**:
  - **Self-Hosted Relay & WebRTC Internet Mode**: Disabled by default and never uses third-party STUN/TURN silently. An opt-in signaling relay with Ed25519-signed, room-secret-authenticated signaling and end-to-end encrypted WebRTC data channels lets two Flitnix instances exchange files when direct LAN discovery is unavailable. Run your own relay with `flitnix-relay`.
  - **Watch Folders & Incremental Synchronization**: Register local folders for incremental sync with a trusted desktop peer, using SHA-256 manifests, bounded debouncing, and non-destructive one-way updates by default; two-way deletions require explicit confirmation.
  - **Consent-Based Media Optimization**: Opt-in JPEG/PNG resizing and optional HEIC/video conversion using host tools when available. Original quality is the default, and original files are never modified.
  - **Mini Drop Mode & Find My Device**: A compact floating window for drag-and-drop receiving plus rate-limited, trusted-device ping alerts between the desktop and paired phones.

### What's New in v0.3.4.1

- **Unbreakable ZIP & file downloads**: Streaming uncompressed ZIP archives now advertise an exact `Content-Length` up front with zero extra reads or buffering, flush before marking completed, and keep mobile download iframes/wake lock alive through a grace window so the ZIP central directory is never cut off.
- **Faster, more stable transfers**: Fixed illegal HTTP/1.1 `Trailer`+`Content-Length` framing, added mid-stream/EOF snapshot checks across archive/direct/sync downloads, enabled concurrent resumable `PATCH` uploads, hardened save-picker streaming writes, tightened rolling stall-deadline refreshes, and fixed WebRTC tunnel post-header reset/truncation handling.
- **Automated release versioning**: `scripts/genversion -sync` updates all tracked version literals across Go, Wails, frontend, locales, and `install.sh` automatically during tagged release builds.

### What's New in v0.3.4.0

- **Responsive, adaptive desktop layout**: The shell, header, sidebar, and every page stay usable at any window size — no hidden headings, overlapping cards, clipped controls, or unnecessary horizontal scrollbars. The header occupies its own space, the main content scrolls independently, `min-width/height: 0` and wrapping prevent siblings spilling over each other, grids collapse to one column when narrow, and long text/controls shrink or wrap.
- **Adaptive sidebar**: Full sidebar when wide, a compact icon rail on narrow windows; every destination and all sidebar functionality preserved.
- **Split-screen & small windows**: Lowered the native minimum window size so snapping and small windows work; no reload needed (pure CSS).
- **Sidebar app icon**: Sidebar branding uses the app icon; mini-mode action labeled **Droplet**; version no longer shows `vundefined`.
- **Cleaner git hygiene**: Build outputs, packages, `.hallmark`, and the Wails-regenerated `frontend/package.json.md5` are not tracked.

### What's New in v0.3.3.0

- **Optional Self-Hosted Relay & WebRTC Internet Mode**: Disabled by default with no silent third-party STUN/TURN. Signed, room-secret-authenticated signaling and end-to-end encrypted data channels let two desktops exchange files when they are not on the same LAN; run your own `flitnix-relay`.
- **Watch Folders & Incremental Synchronization**: Register local folders for trusted-peer sync using SHA-256 manifests, bounded debouncing, and non-destructive one-way updates; two-way deletions require explicit confirmation.
- **Consent-Based Media Optimization**: Opt-in image resizing and optional HEIC/video conversion when host tools are available; original quality is the default and original files are never modified.
- **Mini Drop Mode & Find My Device**: A compact floating drop zone for drag-and-drop receiving, plus rate-limited, trusted-device ping alerts between the desktop and paired phones.

### What's New in v0.3.0

- **Real-Time Events**:
  - Authenticated server-sent events (`GET /api/events` and `GET /guest-api/events`) backed by an in-process pub/sub hub stream transfer, session, device, and discovery updates to both the desktop and the mobile browser.
  - Desktop Wails event coalescing (`flitnix:event`) plus backpressure-aware SSE delivery with TTL/revocation enforcement and seamless polling fallback.

- **System Tray, Background Receiving & Autostart**:
  - Close or minimize to the tray while active sessions and transfers continue; live visibility/DND controls, `Open Flitnix`, and explicit `Quit Flitnix`.
  - Login autostart through a Linux desktop entry, Windows HKCU Run key, and macOS LaunchAgent, with a safe headless fallback.

- **Native OS Notifications & Interactive Approval**:
  - Platform-native notifications on Linux (D-Bus), Windows, and macOS for incoming requests, completed transfers, pairing prompts, and quota warnings.
  - BIDI-safe sanitized text, single-use 128-bit action tokens, state/visibility/quota revalidation, pairing focus protection, privacy filename masking, quiet mode, and per-category settings.

- **Persistent Transfer History & Configurable Retention**:
  - Durable personal history surviving restarts for incoming, batch, phone download, and computer-sharing transfers; searchable and filterable with summary metrics and safe `Open` / `Reveal` / `Reshare` actions confined to the receive directory.
  - Configurable age/count limits (90 days / 5000 records by default) with non-blocking pruning that removes metadata only — never the transferred files.

- **Reliability & Security Hardening**:
  - Lifecycle-safe PATCH-to-PUT fallback with independent section readers and synchronized progress/callback retirement.
  - Per-test receive-directory isolation, cross-platform test lifecycle fixes, and deterministic CI behavior across Linux, macOS, and Windows.

### v0.2.9.0 — Trusted Device-to-Device Sharing

- **Computer-to-Computer Sharing (Desktop ↔ Desktop)**:
  - Send files and whole folders directly between two Flitnix desktops from a dedicated GUI, over TLS 1.3 peer sessions with TOFU/host-identity enforcement and explicit approval on the receiving desktop.
  - Peer transfer jobs report state, verification, and trusted-peer status; queued jobs can be cancelled and completed jobs cleared from the UI.
  - The desktop picks nearby peers or connects by address, optional six-digit code, and expected host identity.

- **Discovery & Trusted Devices**:
  - Automatic LAN peer discovery with signed announcements and anti-spoofing checks.
  - Six-digit connection codes for phone/browser sessions, with rotation, expiry, and rate limiting.
  - Mobile trusted-device pairing with persistent device policies: visibility mode, auto-approve limits, and executable/script restrictions.
  - Desktop visibility modes (Hidden, Everyone, Trusted Only, Temporary Everyone) govern who may see and send to a device.
  - Cross-platform firewall diagnostics in Connection Doctor help resolve blocked peer connections.

- **Reliability, Security & UI Polish**:
  - Hardened device-pairing key encapsulation, LAN anti-spoofing, and TLS/TOFU enforcement; iOS Safari download fallback improvements.
  - Transfer performance improvements from eliminating fsync/JSON bottlenecks, with an accurate speed display.
  - Approval Inbox redesign: compact device identity and status (`QR Session · Unpaired` or trusted status), clear file/batch details and storage warnings, and accessible Approve/Reject actions — replacing an oversized empty QR placeholder.
  - Test isolation: automated tests use per-test temporary receive directories and fail loudly if they would fall back to the real Downloads folder; macOS and non-macOS test helpers live in separate platform-specific files.

### v0.2.8 — Unbreakable Transfers

- **Unbreakable Transfers**:
  - Resumable chunked uploads (`HEAD`/`PATCH`, authoritative committed offset, no restart from byte zero) with durable `.part` + HMAC-signed `.meta` checkpoints, fsync ordering, atomic publication, and startup crash recovery; corrupted staging is quarantined individually.
  - Pausing no longer cancels or erases partial progress: **Pause** keeps committed bytes and `.part`/`.meta`, returns `409 paused`, and **Resume** continues from the exact committed offset; **Discard** removes partials.
  - Bounded automatic retry with exponential backoff + jitter, `/ping` reachability checks, `HEAD` offset reconciliation, `Retry-After` handling, permanent-error fail-fast, and Wi-Fi roaming recovery for uploads and downloads.
  - Resumable HTTP downloads (`Range`, `If-Range`, `ETag`, `206`, `416`, `Content-Digest`) with source-mutation protection; a phone-side pause + resume re-activates the transfer with committed progress intact and progress re-shown on desktop.
  - Storage quota and disk-space protection (atomic reservations, mid-stream checks, HTTP `507`, cross-platform free-space probing) and atomic crash-safe publication with no incomplete files left behind.

- **Direct High-Speed Streaming Uploads**:
  - High-throughput, single-pass HTTP streaming directly from browser storage to desktop with zero whole-file memory buffering.
  - Off-main-thread transport: uploads run in a dedicated Web Worker with an automatic main-thread fallback, so UI painting and progress math never compete with the socket write path.
  - Paint-throttled progress: host and guest progress panels repaint at most five times per second, restoring the sustained throughput of earlier releases.
  - Incremental single-pass SHA-256 integrity verification hashes data on the fly during the write pass without duplicate reads or storage synchronization stalls.
  - Sequential transfer queue preserving low CPU and RAM consumption on phones and laptops.
  - Unbreakable, resumable transfer: interrupted or paused transfers preserve committed bytes and resume from the last durable checkpoint instead of restarting from byte zero; retrying reconciles the server's authoritative committed offset.
- **Guest Drop Box (Multi-Device Upload Room)**:
  - Collect photos, videos, and documents from an entire group, classroom, or meeting without requiring anyone to install an app.
  - Guests scan a single QR code with their phone camera to request entry.
  - Dual host-approval gates: approve guests to join, then approve incoming files before they are accepted.
  - Strict destination isolation: each guest's uploads are placed in their own private subfolder (`Flitnix Guest Drop/<Room>/<Guest>/`).
  - Upload-only security: guests cannot see or download files shared by the host or other guests.
- **Hardened Pairing & Device Security**:
  - Ephemeral token exchange and local pairing verification with exponential lockout backoff after repeated failed attempts.
  - Device name sanitization strips ANSI escape sequences, control characters, and Unicode bidi overrides.
  - Path traversal protection and Windows reserved device name rejection (`CON`, `PRN`, `AUX`, `NUL`, `COM1..9`, `LPT1..9`, and trailing dots/spaces).
- **Safe File Publication & Collision Handling**:
  - Two-phase staging with atomic publication ensures incomplete, cancelled, or corrupted streams never leave phantom or corrupted files.
  - Automatic collision-avoidance numbering preserves existing destination files without accidental overwrites.
- **Smoothed, Efficient Progress Reporting**:
  - Time-throttled progress updates (~50 ms interval) reduce UI event overhead by over 99% during gigabyte-scale transfers while ensuring immediate 100% completion delivery.
  - Rolling delta Exponential Moving Average (EMA) speed calculation eliminates erratic Wi-Fi throughput spikes with real-time ETA estimates.
- **Connection Doctor & Quick Text**:
  - One-click desktop diagnostics resolving connectivity issues between mobile devices and your computer.
  - Runs 7 automated checks: network adapter presence, IPv4 address validation, port 43821 availability, `/healthz` HTTP loopback probe, Wi-Fi client isolation warnings, host binding reachability, and multi-homed routing guidance.
  - Instant, bidirectional note and URL sharing strictly bounded to 64 KiB with UTF-8 validation, HTML neutralization, and protocol guards (`http://` and `https://` only).
- **No Mobile App Required & Local-First**:
  - The mobile interface runs in any modern browser (Safari, Chrome, Firefox) without App Store downloads or user accounts.
  - By default all transfers stream directly over your local Wi-Fi or mobile hotspot with no external relay or tracking. An opt-in self-hosted relay and WebRTC mode is available when peers are not on the same LAN; it never uses a third-party service unless you configure one.

---

## Installation

### One-Command Quick Install

#### Linux and macOS (POSIX sh)
```bash
curl -fsSL https://raw.githubusercontent.com/RobinMillford/flitnix/main/install.sh | sh
```

*Inspect-first option:*
```bash
curl -fsSL https://raw.githubusercontent.com/RobinMillford/flitnix/main/install.sh -o install.sh
less install.sh
sh install.sh
```

The installer automatically detects your operating system, CPU architecture, and distribution package manager (`.deb`, `.rpm`, or `.tar.gz`), verifies SHA-256 checksums, and installs the application.

#### Windows (PowerShell)
Open PowerShell and run:
```powershell
irm https://raw.githubusercontent.com/RobinMillford/flitnix/main/install.ps1 | iex
```

*Inspect-first option:*
```powershell
Invoke-WebRequest -Uri https://raw.githubusercontent.com/RobinMillford/flitnix/main/install.ps1 -OutFile install.ps1
Get-Content install.ps1 | more
.\install.ps1
```

---

### Manual Downloads

Official standalone binaries and packages are available on the [Releases page](https://github.com/RobinMillford/flitnix/releases):

| Operating System | Package Format | Architecture | Description |
| :--- | :--- | :--- | :--- |
| **Linux (Fedora, RHEL, CentOS, openSUSE)** | `.rpm` | `x86_64` | Native RPM package with desktop integration & icons |
| **Linux (Debian, Ubuntu, Mint, Pop!_OS)** | `.deb` | `amd64` | Native Debian package with desktop integration & icons |
| **Linux (Generic / Arch / Void / Alpine)** | `.tar.gz` | `x86_64` | Standalone archive with automated install script |
| **Windows (10 / 11)** | `.exe` | `x64` | Setup installer with desktop shortcut and uninstaller |
| **macOS (11+ Big Sur through Sequoia)** | `.dmg` | Universal | Disk Image with drag-and-drop `/Applications` install |
| **macOS (11+ Portable)** | `.zip` | Universal | Standalone compressed application bundle |

Every release includes a verified `SHA256SUMS.txt` manifest.

---

## Platform Compatibility & Project Status

### Flitnix v0.3.4.1 Project & Release Status

| Platform / Target | Minimum Version | Status | Verification & Readiness Notes |
| :--- | :--- | :--- | :--- |
| **Linux (Desktop)** | Fedora 39+, Ubuntu 22.04+, Debian 12+, Arch Linux | **Locally Verified** | Full test suite and race detector clean; native packaging (`.deb`, `.rpm`, `.tar.gz`) locally built and verified; single-pass direct streaming engine active. |
| **Windows (Desktop)** | Windows 10 (1809+) / Windows 11 (64-bit) | **CI Pending** | Single-pass streaming and atomic collision-safe publication verified; local repeated tests pass (50/50); remote Windows GitHub Actions CI confirmation pending. Authenticode code signing pending. |
| **macOS (Desktop)** | macOS 11.0 Big Sur or later | **Native Validation Pending** | Universal binary configuration present (`.dmg` / `.zip`); direct streaming upload engine cross-compiled; native hardware execution, code signing, and notarization pending. |
| **Mobile Browsers** | iOS 14+ (Safari), Android 8+ (Chrome, Firefox, etc.) | **Automated Tests Passed** | Direct single-pass HTTP streaming with native progress reporting and wake-lock test suites pass; physical mobile device validation across diverse hardware pending. |
| **Physical RF Wi-Fi & Power Loss** | All Platforms | **Deferred** | Physical multi-room RF Wi-Fi roaming, AP handoff, and hardware sudden power-loss testing are explicitly deferred to post-v0.3.4.1 evaluation tracks. |

---

## Architecture & Security

```
+-------------------------------------------------------------+
|                         Desktop                             |
|  +--------------------+         +------------------------+  |
|  |   Svelte 5 UI      |         |   Local HTTP/WS Server |  |
|  | (Dark Navy / Cyan) | <-----> |   (Go stdlib + Wails)  |  |
|  +--------------------+         +------------------------+  |
+---------------------------------------------^---------------+
                                              |
                          Local Wi-Fi / LAN   | (No Cloud Relay)
                                              v
                                  +-----------------------+
                                  |     Phone Browser     |
                                  | (Mobile Web Transfer) |
                                  +-----------------------+
```

1. **Ephemeral Local Sessions**: Each pairing generates a cryptographic session token. Unauthenticated requests from outside devices are rejected.
2. **Atomic Publication Guarantee**: Incoming uploads stream into temporary staging files. Files are verified and atomically moved into your target folder only when complete.
3. **Publication-Reservation Race Protection**: If a cancellation arrives while a write is committing to disk, Flitnix preserves the invariant that successfully published files remain marked as completed.
4. **No External Network Dependencies**: Flitnix does not communicate with external analytics services, telemetry collectors, or third-party servers.

---

## Development & Building

### Prerequisites

- [Go](https://golang.org/) 1.24+ (1.27+ recommended)
- [Node.js](https://nodejs.org/) 22+ & npm
- [Wails v2](https://wails.io/): `go install github.com/wailsapp/wails/v2/cmd/wails@latest`
- Linux build dependencies (Fedora: `sudo dnf install gtk3-devel webkit2gtk4.1-devel`; Ubuntu: `sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev`)

### Live Development

Run live development with hot module reloading:

```bash
# On Fedora/modern Linux:
wails dev -tags webkit2_41

# On Windows / macOS:
wails dev
```

### Production Build

```bash
# Linux
wails build -tags webkit2_41

# Windows (with NSIS installer)
wails build -nsis

# macOS
wails build
```

The application version is not edited by hand. Every `wails build` runs
`scripts/genversion`, which stamps the tag being built into the binary, so the UI,
CLI, and updater always report the release you tagged. It resolves the version
from `FLITNIX_VERSION`, then `GITHUB_REF_NAME` in CI, then the nearest git tag:
tag `v0.2.7.5` and the next build reports `v0.2.7.5` with no source edits.

### Running Tests

```bash
# Go unit and integration tests
go test -count=1 ./...

# Concurrency race detector on transfer & server packages
go test -race ./internal/transfer ./internal/server .

# Frontend unit tests and type checks
cd frontend
npm test
npm run check
```

For detailed test coverage information and subsystem test layouts, see the [Test Suite Index & Guide](tests/README.md).

---

## Project Documentation

- [Architecture & Subsystem Design](docs/architecture.md) — Deep dive into Guest Drop Box, Connection Doctor, Quick Text, and reliability engines.
- [Contributing Guidelines](CONTRIBUTING.md) — How to develop, submit bug reports, and create pull requests.
- [Security Policy](SECURITY.md) — How to report security vulnerabilities responsibly.
- [Changelog](CHANGELOG.md) — Version history and release notes.
- [Test Suite Guide](tests/README.md) — Comprehensive guide to the test architecture.

---

## License

Flitnix is free software licensed under the [GNU Affero General Public License v3.0 only](LICENSE) (`SPDX: AGPL-3.0-only`). You can redistribute it and/or modify it under the terms of the GNU Affero General Public License as published by the Free Software Foundation, version 3 of the License. See the [`LICENSE`](LICENSE) file for the full license text and official terms, or visit <https://www.gnu.org/licenses/agpl-3.0.html>.

### Historical Releases & Apache 2.0 Compatibility

Historical releases of Flitnix (versions v0.1.0 through v0.2.5) were distributed under the [Apache License, Version 2.0](LICENSES/Apache-2.0.txt) and remain available under those terms. Rights previously granted under Apache 2.0 are preserved and not revoked. Components and contributions originating under Apache 2.0 remain governed by their applicable notices. The complete Apache 2.0 license text is preserved in [`LICENSES/Apache-2.0.txt`](LICENSES/Apache-2.0.txt).

### Third-Party Software & Font Notices

See the [`NOTICE`](NOTICE) file for third-party software, libraries, and font notices (including the Nunito font under the SIL Open Font License 1.1 and bundled libraries under permissive licenses).
