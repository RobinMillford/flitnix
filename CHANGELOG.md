# Changelog

All notable changes to Flitnix will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

---

## [0.3.5.1] - 2026-12-21

### Fixed — Resilient Disconnect Recovery & Resume (Phone ↔ PC)
- **Mid-chunk upload preservation**: On clean read interruptions and pauses (`ErrChunkInterrupted` / `ErrUploadPaused`), `SubmitChunk` checkpoints already-received bytes and marshaled SHA-256 state into `.part` + signed `.meta` instead of throwing away up to a full chunk on every Wi-Fi/hotspot drop or screen lock (zero fast-path overhead).
- **Resumed download completion tracking**: Both Tier 1 (immutable) and Tier 2 (mutable) single-file handlers mark resumed `Range` downloads `completed` when `rangeStart + read` reaches EOF (and handle zero-byte files) so continuation downloads finish cleanly and publish digests.
- **Offline-aware mobile auto-retry & resume**: Added `offline` listeners and paused retry budgets while `navigator.onLine === false`, woke parked retries and auto-resumed interrupted resumable uploads on `online` and `visibilitychange`, raised `MAX_AUTO_RETRIES` to `12`, treated `409 offset_mismatch` as resumable/transient using `expectedOffset`, and added `offline`/`online` reconciliation to Guest Drop Box.
- **Download resume preservation**: Kept open `showSaveFilePicker` handles on exhaustion so users can tap **Resume Download** (via `Range` + `If-Range`) instead of restarting from zero, allowed transient retries when `received == 0`, kept native mobile download iframes alive across a 60s grace window on interruption, and offered **Resume Download** using the existing continuation grant URL (including after 2-minute progress expiry).
- **ZIP abort framing**: Flush buffered ZIP header bytes before `abortResponse()` on mid-stream source errors (without calling `zw.Close()`) so clients receive HTTP `200 OK` + truncated body failure instead of connection `EOF`.

### Changed — Transfer Speed Optimizations
- **Pipelined SHA-256**: Added zero-copy, double-buffered `transfer.PipelinedSHA256` (enabled for transfers ≥ 4 MiB) to overlap background SHA-256 hashing with disk/socket I/O on large uploads and downloads with bit-exact digests.
- **Reduced hot-path syscalls & lock contention**: Refreshed `stallBodyReader`/`stallWriter` deadlines strictly on time (`min(250 ms, stall/4)`) instead of every 256 KiB; raised `progressFlushBytes` to 4 MiB and mid-stream snapshot checks to 8 MiB / 250 ms (keeping start and EOF checks unconditional).
- **Buffer, chunk & ZIP coalescing**: Coalesced `zip.NewWriter` output through a pooled `bufio.Writer`, tuned `CopyBufferSize` to 512 KiB (keeping rate-limiter burst capped at 256 KiB), doubled `DefaultChunkSize` to 32 MiB (safe with mid-chunk checkpointing), and allowed 4 concurrent small-file uploads on the phone worker pool.

---

## [0.3.5.0] - 2026-12-20

### Added — Share from Anywhere (Open With & File-Manager Integration)
- **Cross-OS user-scoped registration (`internal/shellint`)**: Added zero-admin/zero-root file-manager integration managed from Settings → General (**Share from File Manager (Open With)**) with Enable / Refresh / Remove controls and live status.
- **Linux**: XDG Open With (`flitnix.desktop` with expanded MIME types and cleaned `Categories=Network;FileTransfer;`), KDE Dolphin service menus for both Plasma 6 (`kio/servicemenus`) and Plasma 5 (`kservices5/ServiceMenus`), Cinnamon Nemo action, XFCE Thunar **Send To**, GNOME Files (Nautilus) script, and MATE Caja script, honoring `XDG_DATA_HOME` and `XDG_CONFIG_HOME`. Updated `nfpm.yaml` to package Nemo, Plasma 5, and Thunar Send To entries.
- **Windows**: Per-user `HKCU\Software\Classes` Open With (`Applications\<exe>`, `SupportedTypes=*`, `MultiSelectModel=Player`, `*\OpenWithList\<exe>`), Explorer context menus for files, folders, folder backgrounds, and drives (with trailing `\.` on `%V`/`%1` to prevent drive-root quote escaping), per-user `SendTo\Flitnix.lnk` for >15-file multi-select batches, and `SHChangeNotify(SHCNE_ASSOCCHANGED)` for immediate Explorer refresh.
- **macOS**: Launch Services registration (`lsregister -f`), user-scoped Finder Quick Action install/remove in `~/Library/Services`, immediate Services refresh (`pbs -update`), and running `build/darwin/package-macos.sh` in the macOS release workflow so DMG/ZIP builds bundle the Quick Action.
- **Instant handoff & session auto-start**: External file/folder launches emit `shares:added` to switch to the Personal Transfer tab, display a toast, bring the window forward, and auto-start a default sharing session via an atomic-guarded `autoStartSessionIfIdle()` helper (preventing duplicate sessions with `AutoStartSession`).

---

## [0.3.4.1] - 2026-12-19

### Fixed — Transfer Integrity, ZIP Reliability, and Stability
- **Unextractable/truncated ZIP archives**: Predict exact wire `Content-Length` up front for uncompressed (`zip.Store`) streaming archives (ZIP32 and ZIP64, matching Go `archive/zip` thresholds) with zero extra reads or buffering so mobile browsers and download managers detect truncation instead of saving corrupt `.zip` files.
- **Premature download teardown**: Keep hidden mobile download iframes and wake lock active through a grace window after server completion so buffered bytes (including the ZIP central directory) finish draining to storage; flush responses *before* recording completed progress/SHA-256 digests.
- **RFC 9112 framing & mid-stream mutations**: Remove illegal `Trailer` headers alongside `Content-Length`; expose `Content-Digest` as a regular header on small direct downloads (`<= 1 MiB`) and record verified SHA-256 on progress/`DownloadRegistry`. Enforce snapshot checks mid-stream and at EOF across archive, direct download, and sync pull endpoints.
- **Save-picker streaming corruption**: Commit chunks to disk before advancing `received` and the incremental hasher, bound retry resets on flaky streams, stop requesting `Range` on non-rangeable/archive downloads, and stop silently falling back to native downloads after streaming has started.
- **Parallel resumable uploads & stall handling**: Add `ClaimChunkConcurrent` for `X-Flitnix-Stream: parallel` PATCH uploads, sync rolled-back server offsets, match batch snapshots by `item.id`, require full-range coverage before completing `Range` downloads, and refresh rolling stall deadlines before reads/writes using `min(250ms, stall/4)`.
- **Remote WebRTC tunnel**: Recover `http.ErrAbortHandler` into a stream reset, detect truncated `Content-Length` responses on both Go and JS sides, replace the shared `sync.Once` on `clientStreamState` with a mutex + `readyClosed` flag so post-header resets/`Close()` always unblock body readers, and re-check `bufferedAmount` during backpressure waits.

### Changed — Automated Release Versioning
- Extended `scripts/genversion` with `-sync` and `-version` to update version literals across Go, Wails, frontend, locales, and `install.sh` in one command, and wired `go run ./scripts/genversion -sync` into all Linux, Windows, and macOS release jobs in `.github/workflows/release.yml`.

---

## [0.3.4.0] - 2026-12-01

### Changed — Responsive, Adaptive Desktop Layout
- **Global shell**: app root fills the viewport; single responsive flex shell; header occupies its own layout space and can no longer overlap page titles/descriptions/controls; `min-height: 0` / `min-width: 0` on nested flex & grid regions; independent main-content scrolling (scroll container reserves space, bottom content reachable); sidebar scrolls independently.
- **Header height**: fixed `height: 68px` replaced with `height: auto; min-height: 68px`; header actions/title wrap; header and content share one measure. No page heading hidden behind the header.
- **Adaptive sidebar**: full sidebar when wide; compact icon rail on narrow windows; every navigation destination preserved (labels visually hidden but kept in the accessibility tree); badges preserved; no functionality removed; no hardcoded offsets.
- **Responsive content**: `max-width: 100%`, `overflow-wrap: break-word`, `box-sizing: border-box`, wrapping rows, `min(...)` width floors; two-column layouts become single-column when narrow; `.wf-grid` / `.history-stats-grid` responsive grids preserved; no unnecessary horizontal scrollbars; nothing hidden to avoid overflow.
- **Breakpoints**: consolidated to one compact breakpoint; removed duplicated/conflicting `960px` / `900px` / `60rem` overlaps; works across Wails WebViews on Linux, Windows, macOS; no JS resize required.
- **Personal Transfer / Computer Sharing / Guest Drop Box / Templates / Trusted Devices / Transfer History / Audit History / Settings / Connection Doctor**: per-page responsive fixes; controls stay usable; nothing clipped; vertical scrolling preserved.
- **Native window (Wails v2)**: `MinWidth` 720→640, `MinHeight` 560→480 to allow split-screen/small windows (no unnecessarily large minimum); `100vh` + `100dvh`; `wails.json` `productVersion` → `0.3.4.0`.
- **Sidebar branding**: app icon; mini-mode button labeled Droplet; version no longer `vundefined`.

### Changed — Release
- Bump version to **0.3.4.0** (UI + `wails.json`, `frontend/package.json`(+lock), `internal/version`, README, this changelog, locale fallbacks). Release **tag** to be created by the maintainer; `scripts/genversion` stamps the binary from `FLITNIX_VERSION` / `GITHUB_REF_NAME` / nearest git tag.

### Changed — Repository hygiene
- `.gitignore`: ignore build outputs, native/package artifacts, Wails `build/bin`, `frontend/dist`, caches, `.hallmark`, and `frontend/package.json.md5`; stop tracking the generated `frontend/package.json.md5`. No build packages or runtime artifacts committed on this branch.

---

## [0.3.3.0] - 2026-11-30

### Added — Advanced & Optional Features
- **Optional Self-Hosted Relay / WebRTC Internet Mode**:
  - Added `internal/remote` (`Config`, `SignalingClient`, `RelayServer`, `E2ESession`, `TunnelMux`, `PeerSession`, `Manager`) with Pion WebRTC DTLS DataChannels, Ed25519 + room-secret signed signaling (`ReplayCache`), DTLS-fingerprint-bound X25519/XSalsa20-Poly1305 E2E payload encryption, SAS verification, and strict opt-in (`RemoteModeEnabled = false` default, zero silent 3rd-party relays, explicit metadata disclosure).
  - Added standalone stateless relay binary `cmd/flitnix-relay` (WebSocket signaling + optional Pion STUN/TURN UDP relay, zero file storage, optional Bearer auth & TLS), Settings Remote configuration UI (`SettingsView.svelte`), Connection Doctor `open_remote_settings` Wi-Fi isolation action (`internal/doctor`), and mobile browser WebRTC fallback (`internal/server/assets/remote-webrtc.js`, `index.html`, `app.js`, `upload-client.js`).
- **Watch Folders & Incremental Folder Synchronization**:
  - Added `internal/sync` (`FolderStore`, `Manifest`, `HashCache`, `EchoGuard`, `Manager`, `PeerTransport`) using `fsnotify` debounced watching (`500ms`), strict `CanonicalizeRoot` / `ConfinePath` symlink-escape and path-traversal rejection, non-destructive default conflict handling, echo-loop suppression, and explicit `TwoWayDeleteAuthorized` guardrails.
  - Added `POST /api/sync/diff` and `GET /api/sync/file` endpoints (`internal/server/sync_routes.go`), mutual TLS 1.3 desktop peer sync transport (`app_sync.go`), reuse of existing resumable chunked upload/SHA-256 verification (`OpenPartDirectRelative`, `SetUploadTargetDir`, `X-Flitnix-Sync-Folder-ID`) yielding to manual transfers, and Watch Folders panel in `TrustedDevicesView.svelte`.
- **Consent-Based Media Compression & Format Compatibility**:
  - Added `internal/media` (`ProbeCapabilities`, `Manager`, image JPEG/resize encoder, optional `ffmpeg`/`magick`/`sips` HEIC & video adapters) with strict `Original Quality` default (zero conversion overhead / byte-identical pass-through when disabled).
  - Added pre-send size estimates, savings previews, EXIF/metadata loss & quality warnings, non-destructive bounded temporary storage cleanup, and consent-based opt-in UI on desktop (`app_media.go`, `PersonalTransferView.svelte`) and mobile (`internal/server/assets/media-optimize.js`, `index.html`, `app.js`).
- **Floating Desktop Drop-Zone Widget & Find My Device Ping**:
  - Added Mini Drop Mode (`app_compact.go`, `App.svelte`) with compact `340x360` floating window toggle, Always-on-Top option, saved full-window size/position restoration, drag-and-drop sharing, and one-click return to full mode.
  - Added rate-limited bi-directional Find My Device ping alerts (`internal/server/ping_alert.go`, `POST /api/ping-alert` with 5s cooldown / `429 Retry-After`, SSE `TypeDevicePingAlert`, mute controls, desktop device ping buttons in `TrustedDevicesView.svelte`, and mobile chime/vibration controls in `app.js`).

## [0.3.2.0] - 2026-11-29

### Added — Productivity, UX & Maximum Transfer Performance
- **Media Thumbnails, Previews & Gallery Selector**:
  - Added pure-Go safe media inspection & bounded LRU thumbnail cache (`internal/preview`: JPEG, PNG, WebP, range-aware video/audio, PDF, plain text), explicit active-content blocking for SVG/HTML (`415` + sandbox CSP), authenticated `/api/files/{id}/thumb` & `/api/files/{id}/preview`, Wails desktop `/local-preview/...` asset handler, Desktop grid/list gallery toggle & lightbox (`FilePreviewModal.svelte`), and non-blocking mobile `<canvas>` upload thumbnails (`upload-client.js` / `app.js`).
- **Duplicate Detection & Configurable File Conflict Policy**:
  - Added four conflict policies (`keep_both` default with zero hashing overhead, `skip_identical`, `overwrite` explicit opt-in with symlink/directory refusal, and `ask`), preflight size + verified SHA-256 checks (`POST /api/batches/preflight`), and clear item outcomes (`transferred`, `skipped`, `replaced`, `renamed`, `failed`) while leaving Guest Drop Box unchanged.
- **Adaptive Transfer Concurrency & Queue Management**:
  - Upgraded `transfer.Coordinator` to bounded multi-lease scheduling (`Auto` default: up to 4 concurrent streams for small files `<10 MiB`, <=2 for medium files `10–100 MiB`, sequential for large files `>=100 MiB`; configurable `1–4` streams), session/batch/item Pause & Resume, Drag-to-Reorder, Prioritize Next (`/api/queue/*`), O(N^2) compact acknowledgement elimination, and a bounded 3-worker mobile pool (`upload-client.js`).
- **Automatic Media Organization & Destination Profiles**:
  - Added direct-write destination subfolder organization (`flat` default, `by_device`, `by_type`, `by_date`) inside `transfer.Store` (`OpenPartOrganized`, `AllocateFolderRootOrganized`) with `SanitizeName`/`withinDir`/symlink confinement and zero post-transfer copying, plus switchable Destination Profiles in Settings.
- **Mobile Theme, Localization & File Search/Filter**:
  - Added `system` / `light` / `dark` themes (`styles.css`, `index.html`, `guest.html`), synced `frontend/src/locales/` mobile & guest catalog (`internal/server/assets/locales/en.json`), and instant client-side shared file search + `All`/`Images`/`Videos`/`Documents` filter pills.
- **Bandwidth Limiting & Persistent Scheduled Transfers**:
  - Added optional token-bucket upload/download rate limiting (`internal/transfer/ratelimit.go`, Unlimited `0 B/s` default zero-overhead bypass, `5 MB/s`, `20 MB/s`, Custom KB/s, plus dynamic low-speed stall scaling for `~512 KB/s` throttling) and persistent local desktop-to-desktop scheduled transfers (`internal/schedule`, `peer_schedule.go`) respecting TLS + approval gates.
- **macOS Finder & Windows File Manager Integration**:
  - Added `shareBatchCoalescer` (`share_coalesce.go`) merging rapid multi-file invocations within 300ms into a single validated `ExtractSharePaths` share batch, Windows Explorer `MultiSelectModel="Player"` + `$SENDTO\Flitnix.lnk` installer rules (`build/windows/installer/project.nsi`), and a macOS Finder Quick Action workflow (`build/darwin/QuickAction`) that opens selected files via the app's `OnFileOpen` handler, while preserving Linux Nautilus/Dolphin integration. No macOS Share Extension is bundled because the repository has no Xcode target or entitlements to build and sign one.

## [0.3.1.0] - 2026-11-28

### Added — Secure & Advanced Sharing
- **Encrypted Peer/CLI Transport & Optional Local HTTPS**:
  - Extended TLS 1.3 with Ed25519 host identity verification and `LastAddress` TOFU pinning for Desktop-to-Desktop transfers and the `flitnix send` / `flitnix pair` CLI commands. Added opt-in `RequireEncryptedTransport` strict mode that refuses plaintext CLI fallback; `flitnix known-hosts` manages local pins, and `flitnix serve` honours `LocalHTTPSEnabled`. Desktop peer transfers always use TLS 1.3 and have no plaintext fallback.
  - Added opt-in Local Root CA HTTPS (`internal/server/local_https.go`, `LocalHTTPSEnabled`) with SNI routing on port `43821`, LAN IP + `flitnix-<host>.local` SAN certificates, `GET /local-ca.crt`, and Settings Local CA Export/Removal while preserving zero-friction LAN HTTP for guest QR sharing.
- **Installable Mobile PWA & Web Share Target**:
  - Added web app manifest (`/manifest.webmanifest`), shell-only Service Worker (`/sw.js`), offline shell page (`/offline.html`), and OS Share Sheet Web Share Target (`POST /share-target`) queueing files directly via IndexedDB handles with explicit `#share-target-card` user confirmation.
- **Multi-Recipient Local Sharing Rooms**:
  - Extended Guest Drop Box (`internal/guest`, `/guest-api/*`, `GuestDropBoxView.svelte`, `guest.html`/`guest.js`) with `upload_only`, `download_only`, and `two_way` modes backed by room-isolated `transfer.Registry` instances, bounded concurrent download streaming (`grants.go`, `archive.go`), preserved independent guest-join & upload approval gates, and private per-guest upload isolation.
- **PIN-Protected, Expiring & Download-Limited Sessions**:
  - Added salted iterative SHA-256 PIN protection (`internal/session/policy.go`) with per-IP rate limiting (`429`), custom absolute expiration deadlines, atomic download caps, and 1-time self-destruct sharing across both Personal Sharing (`/api/pin/status`, `/api/pin/verify`) and Guest Drop Box rooms.
- **Opt-In Trusted Clipboard Synchronization**:
  - Added strictly opt-in (default OFF) transient clipboard sync (`internal/clipboard`) restricted to authenticated trusted devices over `events.Hub` + `/api/clipboard`, with `64 KiB` UTF-8 bounds, echo-loop suppression, OS concealed password-manager filtering, Pause/Resume controls, zero disk/history persistence, and complete Guest Drop Box exclusion.

## [0.3.0] - 2026-11-27

### Added
- **Persistent Transfer History & Configurable Retention**:
  - Added durable, privacy-preserving personal transfer history (`internal/history`, `<dataDir>/history.jsonl`) surviving restarts across incoming, batch, phone download, and computer-sharing transfers, upgraded `TransferHistoryView.svelte` with search, direction/status/date/device filters, summary metrics, pagination, `Open`/`Reveal`/`Reshare` (with strict receive-directory symlink confinement), and safe `Clear History`.
  - Completed configurable history retention (`CurrentSchemaVersion = 6`): configurable age/count limits (`HistoryRetentionDays = 90`, `HistoryMaxRecords = 5000`), non-blocking startup and periodic pruning, and Settings Storage UI controls that prune only metadata without touching transferred files.
- **Native OS Notifications & Interactive Approval**:
  - Implemented `internal/notify` supporting D-Bus `org.freedesktop.Notifications` (Linux), `go-toast/v2` (Windows), and argument-safe macOS notifications, backed by sanitized Pango/BIDI-safe text, single-use 128-bit action tokens, state/visibility/quota revalidation, SAS-only pairing focus protection, privacy filename masking, quiet mode, and per-category settings.
- **System Tray, Background Receiving & Login Autostart**:
  - Implemented `internal/tray` (Linux D-Bus SNI + DBusMenu, Windows Win32 tray, macOS Cocoa `NSStatusBar`, safe headless fallback) and `internal/autostart` (`flitnix.desktop`, Windows HKCU `Run`, macOS `LaunchAgent` plist) with `--background` startup, close/minimize-to-tray preserving active sessions and transfers, live visibility/DND tray controls, and explicit `Quit Flitnix`.
- **Real-Time WebSockets/SSE Event Infrastructure**:
  - Added `internal/events` pub/sub Hub, `docs/ADR-001-realtime-events.md`, authenticated fetch-stream SSE endpoints (`GET /api/events` & `GET /guest-api/events`), desktop `events.Hub` -> Wails `"flitnix:event"` coalescer (`frontend/src/realtimeEvents.ts`), and mobile SSE clients (`app.js`, `guest.js`) with Origin validation, TTL/revocation enforcement, queue backpressure shedding, and seamless polling fallback.
- **Desktop-to-Desktop GUI Sharing & Single-Port TLS 1.3 Multiplexing**:
  - Added single-port TLS 1.3 + HTTP connection multiplexing (`internal/server/tls_mux.go`) backed by each desktop host's Ed25519 self-signed identity certificate (`NewHostIdentityCertificate`), preserving zero-install HTTP QR browsing alongside TOFU-pinned TLS 1.3 desktop transfers (`internal/client/tls.go`).
  - Added `POST /api/peer/challenge`, `POST /api/peer/connect`, `peer_transfer.go` orchestration, bidirectional file/folder staging, live job progress/cancellation, and the dedicated **Computer Sharing** tab (`frontend/src/views/ComputerSharingView.svelte`) across Windows, macOS, and Linux.
- **Automatic Nearby LAN Discovery**:
  - Implemented `internal/discovery` combining standard `_flitnix._tcp.local.` mDNS announcements (`mdns_wire.go`) and UDP multicast (`239.255.43.82:43822`) bound strictly to `internal/netenv`'s active non-VPN interface.
  - Added Ed25519-signed sanitized discovery frames, unlinkable HMAC trusted probes in `VisibilityTrustedOnly`, strict radio silence in `VisibilityHidden`, stale-peer eviction, and live `"discovery:peers"` desktop updates.
- **Firewall Diagnostics & Connection Helper**:
  - Added `firewall_status` as the 8th Connection Doctor check (`internal/doctor/firewall.go`) supporting Windows (`netsh advfirewall`), Linux (`ufw`/`firewall-cmd`/`nft`/`iptables`), and macOS (`socketfilterfw`) with a 1.5s probe timeout, `affectedPort` metadata, copyable OS remediation commands in `ConnectionDoctorModal.svelte`, and mobile reachability tips.
- **Mobile Browser Trusted-Device Pairing & One-Tap Reconnect**:
  - Vendored `nacl-fast.min.js` (`tweetnacl@1.0.3`) and implemented `internal/server/assets/device-crypto.js` using Ed25519 + X25519 + 271-byte SAS verification + IndexedDB storage so standard mobile browsers on plain HTTP LAN origins can pair and reconnect without installing an app or PWA.
  - Added `POST /api/device-sessions/challenge` and `POST /api/device-sessions/verify` (`internal/server/device_sessions.go`), `#device=` one-tap reconnect URLs, and a global desktop SAS pairing approval modal in `App.svelte`.
- **Six-Digit One-Time Connection Code**:
  - Added `internal/session/shortcode.go` (`ShortCodeManager`) issuing `crypto/rand` 6-digit single-use codes with a 3-minute TTL, constant-time HMAC validation, per-IP rate limiting, and `POST /api/connect-code`, paired with a `"Connect with 6-Digit Code"` form on the mobile browser landing page.
- **Device Visibility & Conditional Auto-Approval**:
  - Added a persistent 4-mode visibility state machine (`hidden`, `trusted`, `temporary_everyone` with 10-minute auto-revert, `everyone`) in `internal/devices/visibility.go` and `internal/settings` (`CurrentSchemaVersion = 3`), plus independent QR pause/revoke controls (`SetQRPaused`, `RevokeByDeviceID`).
  - Added per-device conditional auto-approval (`internal/devices/policy.go`) with configurable byte size limits and executable/script blocking (`AutoApproveMaxBytes`, `BlockExecutables`, `BlockScripts`), trust/reason badges, and policy controls in `TrustedDevicesView.svelte` and `PersonalTransferView.svelte`.
- **QR-First Mobile Hardening**:
  - Fixed iOS Safari single-file download fallback, mobile `fmtBytes` reference error, and drag-and-drop styling on `#send-panel`.
- **Original Modification Timestamp Preservation**:
  - Propagated validated sender modification timestamps (`lastModifiedMs`) from the mobile browser (`File.lastModified`) and Go CLI (`client.BuildManifest`) through `POST /api/batches` and `POST /api/uploads`, persisting them in recovery journals and resumable `.meta` sidecars across pauses and restarts.
  - Applied `os.Chtimes` atomically to staged `.part` files prior to publication in both single-pass `PUT` and resumable `PATCH` commits so received files retain their original capture/edit dates immediately upon appearing on disk.
  - Added the `"Preserve original file dates"` setting (`PreserveModTimes`, default ON) in `internal/settings`, Wails bindings, and `SettingsView.svelte`.
- **Browseable Shared-Folder Explorer**:
  - Assigned opaque per-item IDs inside shared folders (`transfer.SourceItem.ID`) and added strictly confined hierarchical folder browsing (`GET /api/sources/{id}/items?prefix=&cursor=&limit=`) without exposing host filesystem paths.
  - Extended `POST /api/download-grants` with selective folder item IDs (`sourceId` + `itemIds`): downloading one file streams directly with full HTTP byte-range resumption (`Accept-Ranges: bytes`), while selecting multiple files across subdirectories streams a targeted ZIP archive.
  - Built an interactive mobile shared-folder explorer in `index.html`, `styles.css`, and `app.js` with `Browse` buttons, breadcrumb navigation, pagination, and multi-file checkboxes across subdirectories.
- **Resumable HTTP Byte-Range Downloads**:
  - Enabled `Accept-Ranges: bytes`, strong file-metadata validators (`ETag: "flit-<size>-<mtime_ns>-<file_id>"`), `Range` (`206 Partial Content`), `If-Range` verification (with `200 OK` full fallback on mismatch or weak validators), `416 Range Not Satisfiable`, and `HEAD` support across mutable single-file download grants (`/api/downloads/{id}`) and direct file downloads (`/api/files/{id}/download`), while keeping OS-immutable Tier 1 (`"sha256-..."`) and Tier 3 dynamic ZIP (`Accept-Ranges: none`) contracts intact.
  - Added mid-stream file-mutation and atomic-replacement guards (`fileMatchesSnapshot`) so modified or swapped source files cleanly abort live streams instead of serving spliced bytes.
  - Upgraded mobile File System Access (`showSaveFilePicker`) streaming downloads in `app.js` with bounded automatic byte-range resumption (`Range` + `If-Range`) and incremental SHA-256 verification.
- **Automatic Stream Retry & Wi-Fi Roaming Recovery**:
  - Implemented `RetryPolicy` and error classification (`internal/client/retry.go`) with jittered exponential backoff (`1s`, `2s`, `4s`, `8s`, `15s` ±20%), `/ping` reachability probing, and automatic `HEAD` + `PATCH` offset recovery in Go CLI (`internal/client`, `send_cli.go`).
  - Added bounded automatic chunk retry and `"Reconnecting — attempt X/Y"` progress UI in the mobile browser (`app.js`) with immediate `online` event wakeup and non-destructive batch sibling preservation.
  - Preserved sessions, coordinator batches, and resumable staging across temporary Wi-Fi drops and IP roaming (`handleNetworkChange` + `AbortActiveUploads` interruption handling).
- **Resumable Chunked Uploads & Crash-Safe Offset Recovery**:
  - Implemented `HEAD` / `PATCH` resumable chunked upload endpoints on `/api/batches/{batchID}/items/{itemID}/content` and `/api/uploads/{id}/content` using `Upload-Offset`, `Upload-Length`, `Upload-Chunk-Size`, and `409 Conflict` offset-mismatch reconciliation while keeping legacy `PUT` streams compatible.
  - Added crash-safe chunk durability (`fsync(.part)` → HMAC-authenticated `.meta.tmp` with incremental SHA-256 hash state → `fsync` → atomic rename → `syncDir`) using an installation-derived `staging-meta-v1` subkey, rolling back uncommitted torn tails automatically.
  - Wired `RecoveryDir` into both desktop (`App`) and `flitnix serve` CLI (`recovery_startup.go`): per-upload quarantine isolation, quota reservation reconstruction, session/coordinator reconciliation, and TTL/orphan staging cleanup.
  - Added non-destructive `PauseBatch`, `ResumeBatch`, `DiscardBatch`, and `DiscardUpload` lifecycle controls in Coordinator, Transfer Service, Wails adapter, and Desktop Svelte UI (`Uploading`, `Paused`, `Interrupted`, `Resuming`, `Completed`, `Failed`, `Discarded`), plus Web Worker `File.slice()` chunking in mobile `upload-worker.js` / `upload-client.js` / `app.js` and Go CLI `internal/client`.
- **Storage Quota & Disk-Space Protection**:
  - Cross-platform filesystem free-space probing (`unix.Statfs` / `GetDiskFreeSpaceEx`) with configurable minimum disk reserve buffer (`BufferReserveBytes`, default `1 GiB`) and optional hard receive cap (`MaxReceiveBytes`).
  - Atomic `QuotaManager` headroom reservations at transfer approval (and auto-approve / guest-room admission), plus mid-stream 4 MiB headroom checks and `ENOSPC` / `ERROR_DISK_FULL` mapping to HTTP `507 Insufficient Storage` (`code: "insufficient_storage"`).
  - Desktop Storage Headroom telemetry in Settings and Approval Inbox (fit/exceeds status indicators) and clear mobile error reporting (`507`) when desktop storage is full.
  - Note: History auto-retention policies are intentionally deferred to the persistent-history work.

---

## [0.2.7.4] - 2026-11-10

### Fixed
- **Restored File-Transfer Throughput**: Large uploads no longer run their HTTP PUT on the browser main thread. Uploads are streamed from a dedicated Web Worker with an identical main-thread fallback, so painting, progress math, and layout work can no longer starve the socket write path.
- **Progress Repaint Throttling**: Host and guest progress panels repaint at most once every 200 ms, with a forced repaint on completion, preventing UI churn from degrading sustained transfer speed on low-end phones.

### Changed
- Added an explicit `worker-src 'self'` Content-Security-Policy directive so the upload worker loads under the hardened header policy.
- Bumped application release version to `v0.2.7.4` across runtime metadata, Wails packaging configuration, frontend UI views, localization catalogs, packaging scripts, and documentation.

---

## [0.2.7.3] - 2026-11-08

### Security
- **Defensive HTTP Response Headers**: Emitted `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, and strict `Content-Security-Policy` with `frame-ancestors 'none'` across all server endpoints to prevent clickjacking and MIME confusion.
- **CSRF Referer Enforcement**: Validated `Referer` headers against `r.Host` on state-changing operations when `Origin` is omitted.
- **Archive Export Hardening**: Hardened Guest Drop Box ZIP export against Zip Slip and path traversal using forward-slash normalization, drive volume removal, and strict room boundary containment checks.
- **Safe Protocol Schemes**: Enforced `http:` and `https:` URL protocol validation in desktop external URL opener to block execution of dangerous or unvalidated URI schemes.

### Changed
- Bumped application release version to `v0.2.7.3` across runtime metadata, Wails packaging configuration, frontend UI views, localization catalogs, and packaging scripts.

---

## [0.2.0] - 2026-10-30

Major release introducing high-performance single-pass streaming, multi-tier buffer pooling, Trusted Devices authentication, Guest Drop Box, Connection Doctor, Quick Text sharing, and enhanced desktop integration.

### Added
- **Transfer Engine v2 & Single-Pass Streaming**:
  - Immediate-start single-pass file and ZIP archive downloads with pipelined SHA-256 digest computation (`PipelinedHashReader`).
  - Standard RFC 9530 `Content-Digest` HTTP header support for client-side download integrity verification.
  - Multi-tier zero-allocation buffer pooling (`sync.Pool` with 64 KiB, 256 KiB, and 1 MiB tiers) reducing memory churn and GC pressure during multi-gigabit LAN transfers.
  - Bounded-memory streaming verification on mobile clients via Web Streams API (`File.stream()`).
- **Trusted Devices Protocol v1**:
  - Mutual cryptographic device pairing using ECDSA P-256 keys and challenge-response authentication.
  - Configurable auto-accept policies for paired trusted devices with instant token revocation.
  - Dedicated CLI `pair` command for headless device pairing.
- **Guest Drop Box (Multi-Device Upload Rooms)**:
  - Ephemeral multi-device upload rooms with cryptographic invitation capabilities in pairing URLs.
  - Dual host-approval gates: room join approval and per-batch upload review.
  - Sandboxed folder isolation per guest (`Flitnix Guest Drop/<Room-ID>/<Guest-ID>-<Guest-Name>/`).
  - Upload-only access model ensuring complete isolation from host downloads and other guests.
- **Connection Doctor**:
  - Comprehensive 7-check network diagnostic engine evaluating network adapters, IPv4 configuration, port 43821 availability, `/healthz` HTTP loopback probes, client isolation detection, and multi-homed routing.
  - Interactive desktop diagnostic UI and CLI `doctor` subcommand with `--json` output.
- **Quick Text & Link Transfer**:
  - Instant, bidirectional short text and URL sharing with 64 KiB payload bounding and strict UTF-8 enforcement.
  - Safe link preview filtering (`http://` and `https://` only) with clipboard integration.
- **Desktop & CLI Integration**:
  - Single-instance application lock preventing port collisions and duplicate instances.
  - Linux desktop environment integration: Nautilus script (`Share with Flitnix`), KDE Dolphin service menu (`flitnix.desktop`), and standard XDG menu entry.
  - Headless server mode (`flitnix serve`) with interactive terminal approval loop.
  - Terminal file sending client (`flitnix send`) for scripting and automation.
- **Accessibility & Internationalization**:
  - Comprehensive keyboard navigation, focus management, ARIA landmarks, and live status announcements.
  - Modular internationalization framework with localization support.

### Changed
- Refactored download pipeline to stream file bytes immediately without pre-reading or blocking on complete archive construction.
- Enhanced transfer speed calculations with exponential moving average (EMA) smoothing for stable throughput and ETA display.
- Upgraded default package configuration to version 0.2.0 across Linux, macOS, and Windows distribution manifests.

### Security
- Sanitized public repository metadata, commit identities, and confidential advisory paths.
- Added path traversal sanitization and strict capability token verification across all API endpoints.

---

## [0.1.0] - 2026-10-28

Initial public release of Flitnix: fast, private, offline-first local file transfer between desktop and phone.

### Added
- **Local QR Pairing**: One-scan pairing with ephemeral cryptographic session tokens; no accounts or cloud relays required.
- **Mobile Web Client**: Pure browser-based transfer interface served directly by the desktop application. Supports iOS Safari, Android Chrome, Firefox, and other modern browsers without app store downloads.
- **Two-Way Transfers**: High-speed chunked file uploads from phone to desktop and direct downloads from desktop to phone.
- **Atomic Publication Reservation**: Two-phase reservation protocol ensuring that files committing to disk remain completed even if cancellation requests race with the disk write.
- **Session Teardown & Lifecycle Consistency**: Revocation and teardown clean up in-flight staging resources without leaving orphaned files or conflicting states.
- **Multi-Platform Network Discovery**: Automatic network adapter selection and Wi-Fi SSID discovery across Linux (`nmcli`), Windows (Native WLAN API), and macOS (`CoreWLAN`).
- **Dark Navy / Cyan Visual Identity**: Polished desktop UI built with Wails v2 and Svelte 5, and matching mobile interface.
- **Cross-Platform Packaging**:
  - Windows x64 NSIS installer (`.exe`)
  - Linux RPM (`.rpm`) and Debian (`.deb`) packages with desktop entry and hicolor icons
  - Linux manual installation archive (`.tar.gz`)
  - macOS Universal DMG and ZIP archives
- **Automated Installers**:
  - POSIX shell installer (`install.sh`) with distro auto-detection and SHA-256 checksum verification
  - Windows PowerShell installer (`install.ps1`) with architecture checks and SHA-256 validation
- **Automated CI/CD**:
  - GitHub Actions CI workflow executing Go tests, concurrency race detector, and frontend checks
  - Release workflow building cross-platform packages and publishing checksummed draft releases
- **Open Source Licensing**: Distributed under the authoritative Apache License 2.0 (`Apache-2.0`).
