# Flitnix Architecture

Flitnix is a local-first desktop application designed for private, high-speed file transfer between computers and mobile devices without third-party cloud services, external accounts, or mobile app installations. The default path is direct LAN transfer; an optional, strictly opt-in self-hosted WebRTC relay enables remote transfers without changing the local-first default.

---

## 1. High-Level System Overview

```
+-------------------------------------------------------------------------+
|                              FLITNIX DESKTOP                            |
|                                                                         |
|  +-------------------------------------------------------------------+  |
|  |                 Frontend (Svelte 5 + TypeScript)                  |  |
|  |  [Personal Transfer]   [Guest Drop Box]   [Connection Doctor]     |  |
|  +-------------------------------------------------------------------+  |
|                                  | (Wails v2 IPC Bindings)              |
|                                  v                                      |
|  +-------------------------------------------------------------------+  |
|  |                        Desktop Backend (Go)                       |  |
|  |  - app.go (Wails Service Layer)                                   |  |
|  |  - internal/netenv (Network Adapter & Wi-Fi SSID Detection)       |  |
|  |  - internal/transfer (Two-Phase Publication Engine)               |  |
|  |  - internal/guest (Multi-Guest Drop Box Room Manager)             |  |
|  |  - internal/doctor (7-Point Connection Diagnostics Engine)        |  |
|  |  - internal/textmsg (Bounded Plaintext & Link Store)              |  |
|  |  - internal/server (Local HTTP Server, Route Handlers, Assets)    |  |
|  |  - internal/remote (Opt-in WebRTC / Self-Hosted Relay)            |  |
|  |  - internal/sync (Opt-in Watch Folders & Incremental Sync)        |  |
|  |  - internal/media (Opt-in Media Optimization)                     |  |
|  +-------------------------------------------------------------------+  |
+-------------------------------------------------------------------------+
                                   |
             Local Wi-Fi or Hotspot (default path)
             Optional self-hosted WebRTC relay (opt-in)
                                   |
         +-------------------------+-------------------------+
         |                                                   |
         v                                                   v
+-------------------------------+           +-------------------------------+
|     Personal Phone Browser    |           |    Guest Phone(s) Browser     |
|   (/ endpoint with Bearer)    |           |    (/guest with Capability)   |
|  - Full bidirectional files   |           |  - Upload-only file drop      |
|  - Real-time text & links     |           |  - Per-guest isolated folder  |
|  - Real-time speed & ETA      |           |  - Progress, speed & ETA      |
+-------------------------------+           +-------------------------------+
```

---

## 2. Subsystems

### 2.1 Personal Transfer Subsystem (`internal/transfer`, `internal/session`)
- **Single-Pairing Ephemeral Token**: Scanning the desktop pairing QR loads the mobile web app with a 43-character URL-safe base64 token in the fragment (`#token`). The fragment is immediately stripped from the address bar, and the token is supplied strictly via the HTTP `Authorization: Bearer <token>` header.
- **Two-Phase Publication Reservation**: When receiving files from a phone, incoming content streams into temporary staging `.part` files. Upon stream completion, the server checks whether the file transfer was withdrawn by the client; if not, it atomically renames the staging file into the destination folder. If a cancellation races with a successful commit, completed files are safely kept and never corrupted or left in limbo.
- **Batch Transfer Contract**: Handles multi-file and folder hierarchy streaming with atomic item status updates, avoiding orphaned temporary files.

### 2.2 Guest Drop Box Subsystem (`internal/guest`)
The Guest Drop Box turns Flitnix into an upload-only collection room for classrooms, meetings, events, or workshops.

1. **Room Lifecycle**: Rooms transition deterministically through `Starting` → `Active` → `Expiring` (last 5 minutes) → `Expired` → `Ended`. A background manager sweeps expired rooms.
2. **Capability Secret**: The room invite URL embeds a random 32-character capability secret in the URL fragment (`/guest#<secret>`).
3. **Dual Approval Gate**:
   - **Guest Gate**: When a guest enters their nickname and submits a join request (`POST /guest-api/join`), they enter the host's **Pending Guests** approval queue. The host must explicitly approve or decline the guest.
   - **Upload Gate**: For every file a guest queues, a declaration (`POST /guest-api/uploads`) is created in the host's **Upload Inbox**. The host reviews the filename, size, and guest nickname before authorizing the upload.
4. **Per-Guest Token & Cookie**: Approved guests receive a random cryptographically secure token set as an `HttpOnly`, `SameSite=Lax` cookie (`flitnix_guest_token`) and mirrored in memory for `Authorization: Bearer` fallback.
5. **Destination Isolation**:
   ```
   <Chosen Destination>/
     └── Flitnix Guest Drop/
         └── <Room Date and ID>/
             ├── <Guest1 ID>-<Sanitized Nickname>/
             │   └── presentation.pdf
             └── <Guest2 ID>-<Sanitized Nickname>/
                 └── photo.jpg
   ```
   Each guest has an isolated `transfer.Store` scoped to their private directory. Directory creation is lazy (created only upon first approved write), preventing empty folder clutter from idle or rejected guests.
6. **Strict Upload-Only Policy**: Guest endpoints only support upload declarations, upload status polling, and chunked PUT streaming. Guests have zero access to desktop shared files or other guests' files.

### 2.3 Connection Doctor Subsystem (`internal/doctor`)
The Connection Doctor diagnoses why a mobile device cannot connect to the desktop. It runs 7 automated checks:

| Check ID | Diagnostic Test | Failure / Warning Condition | Remediation Guidance |
| :--- | :--- | :--- | :--- |
| `adapter_presence` | Network interfaces | No active network adapter found | Connect to a Wi-Fi network or Ethernet cable. |
| `ipv4_address` | IPv4 configuration | No valid, non-loopback IPv4 address | Ensure DHCP assigned an IP address or configure static IP. |
| `port_available` | Port 43821 availability | Port 43821 already bound by another process | Close conflicting application or restart Flitnix. |
| `server_health` | Local HTTP health probe | `GET http://127.0.0.1:43821/healthz` fails | Restart session or verify firewall rules. |
| `connection_medium`| Wi-Fi SSID / Hotspot | Connected over public/enterprise Wi-Fi | Warn about client isolation; advise using mobile hotspot. |
| `host_reachability`| Host address binding | Bound address not in valid CIDR | Select matching network adapter from dropdown. |
| `multihomed_routing`| Multiple network adapters | Multiple active adapters (e.g. VPN + Wi-Fi) | Choose adapter matching the phone's Wi-Fi network. |

Reports categorize overall health as `PASS`, `WARNING`, or `FAIL` and provide one-click triggers for **Recheck** and **Regenerate QR**.

### 2.4 Quick Text & Link Sharing Subsystem (`internal/textmsg`)
- **Bounded In-Memory Store**: Enforces a strict 64 KiB maximum payload size per message.
- **UTF-8 Validation**: Rejects invalid UTF-8 byte sequences.
- **XSS & Injection Protection**: Renders content strictly as plain text without HTML parsing.
- **Protocol-Strict Link Detection**: Scans messages for URLs; links are accepted only if they strictly begin with `http://` or `https://` (blocking `javascript:`, `data:`, or `file:` schemes). Links open safely with `rel="noopener noreferrer"`.
- **Bidirectional Synchronization**: Supported on both desktop and mobile web interfaces with instantaneous clipboard copying.

### 2.5 Transfer Progress & Recovery Subsystem
- **Smoothed Speed Calculation**: Uses an Exponential Moving Average (EMA) with rolling deltas ($\alpha = 0.3$) over a minimum 250ms sampling window to filter out TCP burst noise:
  $$\text{speed}_{\text{new}} = 0.7 \cdot \text{speed}_{\text{prev}} + 0.3 \cdot \text{speed}_{\text{instant}}$$
- **ETA Computation**: Calculates accurate remaining time estimates:
  $$\text{ETA} = \frac{\text{Bytes}_{\text{total}} - \text{Bytes}_{\text{transferred}}}{\text{speed}_{\text{smoothed}}}$$
- **Resumable Chunked Uploads & Crash-Safe Recovery (`HEAD` / `PATCH`)**: Resumable clients discover the server's authoritative committed byte offset via `HEAD .../content` (`Upload-Offset`, `Upload-Length`, `Upload-Chunk-Size`) and stream bounded sequential slices via `PATCH .../content` (`Content-Type: application/offset+octet-stream`). Each committed chunk is persisted in crash-safe order (`write .part` → `fsync .part` → `write .meta.tmp` with HMAC-SHA256 using an installation-derived `staging-meta-v1` subkey and incremental SHA-256 hash state → `fsync .meta.tmp` → atomic rename `.meta` → `syncDir`) before acknowledging `204 No Content`.
  - **Mid-Chunk Rollback & Sibling Preservation**: If a chunk drops before completion, uncommitted tail bytes are truncated back to the last durably committed `.meta` offset and the coordinator marks the active item `interrupted` while leaving sibling batch items queued intact.
  - **Phases 6–10 Startup Recovery**: `Server.Recover` binds `RecoveryDir` across desktop (`App`) and headless CLI (`flitnix serve`) modes, truncates torn uncommitted tails, cross-validates `.meta` against active sessions and durable coordinator batches, quarantines corrupted/truncated staging artifacts individually to `RecoveryDir/quarantine`, reconstructs storage quota reservations, and purges expired/orphan staging data cleanly.
  - **Automatic Stream Retry & Wi-Fi Roaming Recovery**: Transient transport drops, `408` stalls, `502`/`503`/`504` responses, and `chunk_interrupted` faults trigger bounded jittered exponential backoff (`1s`, `2s`, `4s`, `8s`, `15s` with ±20% jitter, plus browser `online` wakeup), `/ping` reachability checks, and `HEAD` `Upload-Offset` reconciliation in both the mobile client and `internal/client`. Permanent faults (`401`, `404`, `507`, `canceled`, `discarded`, `rejected`, `quarantined`, `digest_mismatch`) fail fast without retrying. Desktop `handleNetworkChange` preserves sessions and resumable staging across temporary Wi-Fi disconnects and IP roaming.
  - **Legacy Single-Pass `PUT`**: Direct single-pass `PUT .../content` streams remain supported for backward compatibility, keeping fail-closed cleanup if interrupted mid-PUT.

### 2.6 Outbound File Integrity Subsystem (`internal/transfer`, `internal/server`)
- **RFC 9530 Structured Field Syntax**: Outbound file and archive downloads emit standard `Content-Digest: sha-256=:<base64>:` headers along with exact `Content-Length` headers, allowing HTTP clients, scripts, and browsers to verify byte integrity without custom protocols.
- **Two-Pass Deterministic Archive Streaming**: Multi-file and folder downloads stream uncompressed ZIP archives (`zip.Store`). To emit an exact `Content-Digest` header prior to transmitting the HTTP body without staging multi-gigabyte temporary files on disk or buffering in RAM, Flitnix uses a deterministic two-pass pipeline:
  1. **Pass 1 (Pre-computation)**: Inspects archive entries, normalizes paths, and truncates timestamps to 2-second resolution (`ModTime.Truncate(2 * time.Second)` for DOS date-time determinism). Streams the exact ZIP headers and entry contents directly into `sha256.New()`, recording the exact archive size and SHA-256 digest with bounded 64 KiB memory.
  2. **Pass 2 (HTTP Response Streaming)**: Sets `Content-Digest` and `Content-Length` headers, then streams the identical ZIP structure directly into the HTTP response socket. An inline tee-hasher verifies the transmitted bytes match the Pass 1 digest; if underlying disk files mutate mid-stream, the server immediately aborts the connection.
- **Single-File Direct Downloads**: Pre-hashes the source file using 64 KiB bounded buffers before emitting `Content-Digest`, then verifies transmission inline.
- **Browser-Side Integrity Verification**:
  - **Streaming File Sink (`showSaveFilePicker`)**: In supported environments (such as Chromium desktops), the browser streams received chunks through `js-sha256` directly into the filesystem handle without in-memory buffering.
  - **Native Download Fallback (`iframe` / direct trigger)**: Standard mobile browsers on plain HTTP local networks do not support the File System Access API. Flitnix routes the download through the browser's native download manager to ensure reliable file saving without memory bloat. A dedicated **Download Integrity** card displays the expected SHA-256 hash with one-click copy, and provides a **Verify Downloaded File** button allowing the user to select the downloaded file from their Downloads folder for zero-install, bounded-memory verification via `File.stream()` (64 KiB chunks).
  - **Client Verification States**: The UI cleanly reports states: `waiting`, `downloading`, `verifying`, `verified`, `failed`, `unavailable`, and `canceled`.

### 2.7 Multi-Interface & IPv6 Networking Subsystem (`internal/netenv`, `internal/server`)
- **Address Family Support**:
  - **IPv4**: Unicast LAN addresses (private RFC 1918 and routable LANs) fully supported.
  - **IPv6 Global Unicast (`2000::/3`) & Unique-Local (`fc00::/7`)**: Fully supported for interface discovery, explicit TCP socket binding (`net.Listen`), session creation, and QR generation (`http://[<ipv6>]:43821/#<token>`).
  - **IPv6 Link-Local (`fe80::/10`) Policy**: Explicitly unsupported for QR onboarding. Standard mobile web browsers (Safari, Chrome) do not reliably parse or route zone IDs (`%iface`) in URL authorities. Flitnix flags link-local candidates as unsuitable for QR pairing with clear guidance.
- **Dual-Stack & Candidate Normalization**: Interfaces with both IPv4 and IPv6 addresses expose both candidates in the network picker. IPv4-mapped IPv6 addresses (`::ffff:x.x.x.x`) are unmapped and deduplicated to prevent phantom interfaces.
- **Explicit Binding Security**: Flitnix binds strictly to the chosen candidate address (never `0.0.0.0` or `[::]`), preventing unintended exposure on secondary network adapters or VPN tunnels.
- **Host & Origin Validation**: Bracketed IPv6 host headers (`[<ipv6>]:<port>`) are parsed and validated strictly against malformed brackets and DNS-rebinding attacks.
- **Physical Network Verification Status**: Automated test suites cover IPv6 discovery, loopback binding, and bracketed HTTP security. Physical mobile phone verification over an actual IPv6-enabled Wi-Fi network requires a dual-stack router and mobile hardware.

### 2.8 Update & Versioning Subsystem (`internal/version`, `internal/update`)
- **Authoritative Semantic Versioning**: `internal/version` defines the single source of truth for application versioning (SemVer 2.0.0). Exposes version metadata, commit hash, build date, and semver comparison utilities (`IsNewer`, `Compare`).
- **Release Feed Discovery**: The Go backend queries GitHub Releases (`/repos/RobinMillford/flitnix/releases/latest`) with an `If-None-Match` ETag caching layer to conserve rate limits. It maps platform and architecture to release assets (`.tar.gz`, `.deb`, `.rpm`, `.exe`, `.dmg`).
- **Two-Stage Cryptographic Integrity Verification**:
  1. **Ed25519 Detached Signature**: Downloads `SHA256SUMS.txt.sig` and verifies the signature of `SHA256SUMS.txt` against the compiled-in official Ed25519 public key.
  2. **SHA-256 Digest Matching**: Parses `SHA256SUMS.txt` to find the expected digest for the target asset and verifies the downloaded binary during streaming using bounded 64 KiB buffers.
- **Platform-Specific Safe Installation Strategies**:
  - **Standalone / Portable Linux (`InstallTypeDirect`)**: Stages the update in a secure temporary directory, sets executable permissions (`0755`), atomically renames over the running binary path (`os.Rename`), and relaunches the application cleanly.
  - **Windows Installer (`InstallTypeInstaller`)**: Downloads the NSIS setup executable (`.exe`), verifies checksum and signature, launches the installer with user privileges, and gracefully exits the running application.
  - **Linux System Packages (`InstallTypePackageManager`)**: If Flitnix is installed system-wide in `/usr/bin/flitnix` via `.deb` or `.rpm`, in-place binary overwrite without root is rejected. Instead, the verified package is saved to the user's Downloads directory and the UI displays the exact package manager installation command (`sudo dpkg -i` or `sudo rpm -Uvh`).
  - **macOS (`InstallTypeManual`)**: Downloads the verified `.dmg` and opens the disk image or download folder for drag-and-drop installation into `/Applications`.

### 2.9 Modernized Design System & Accessibility
- **Slate Token Architecture**: Unified modern palette based on Slate tones (`--bg-app`, `--bg-surface`, `--bg-surface-elevated`, `--text-primary`, `--accent: #3b82f6` dark / `#2563eb` light).
- **Light & Dark Theme Parity**: Full support for system-following, manual dark, and manual light themes with persistent storage and zero contrast regressions.
- **Restrained Motion Design**: Strict transition timings (150ms fast, 200ms base) with complete suppression under `@media (prefers-reduced-motion: reduce)`.
- **Keyboard & Screen Reader Ergonomics**: Full roving `tabindex` keyboard navigation across tabs, visible high-contrast focus rings (`outline: 2px solid var(--accent)`), ARIA live region announcements for transfer approvals, and tabular numerals (`font-variant-numeric: tabular-nums`) to prevent layout jitter during fast byte transfers.

### 2.10 Storage Quota & Disk-Space Protection Subsystem (`internal/transfer`, `internal/guest`, `internal/server`)
- **Cross-Platform Disk-Space Probing**: Queries actual filesystem free space (`unix.Statfs` on Linux/macOS/BSD and `windows.GetDiskFreeSpaceEx` on Windows) after walking up non-existent subdirectories to the nearest existing mount point. When a platform cannot report free space, `unknown` is surfaced clearly in status snapshots rather than failing silently.
- **Configured Buffer Reserve & Hard Cap**: `QuotaManager` compares usable headroom (`FreeBytes - BufferReserveBytes`) against active committed reservations (`Σ max(0, declared - committed)`). When a configured receive cap (`MaxReceiveBytes > 0`) is set, approved in-flight allocations are also bounded against that cap.
- **Admission & Atomic Reservations**:
  - **Pending Declarations (`CheckAvailable`)**: Unapproved batch/upload declarations validate that the incoming size fits within current headroom without locking quota away from sibling requests prior to approval.
  - **Approval / Auto-Approve (`Reserve` / `ReserveBatch` / `Replace`)**: Explicitly approved items, auto-approved batches, and guest room uploads atomically reserve headroom before staging begins. Restored approved transfers from durable recovery logs re-acquire reservations at startup via `RestoreReservation`.
  - **Mid-Stream Safety (`CheckWrite`, `ENOSPC`)**: Upload streaming re-checks remaining disk headroom every `4 MiB` (`diskCheckInterval`) and maps OS `ENOSPC` / `ERROR_DISK_FULL` write failures into typed `ErrInsufficientStorage`, returning HTTP `507 Insufficient Storage` (`code: "insufficient_storage"`) cleanly without panicking or leaving orphan reservations.
- **Scope Boundary**: The storage subsystem delivers real-time disk-space protection, reservation accounting, desktop headroom visibility, and manual cleanup. Automated transfer-history retention and auto-pruning policies are handled by the persistent-history subsystem.

### 2.11 Resumable HTTP Byte-Range Download Subsystem (`internal/server`)
- **Strong Validators Across All Shared Single Files**:
  - **Tier 1 (OS-Enforced Immutable)**: Preserves `"sha256-<hex>"` ETags and OS mandatory lock / read-only volume enforcement across continuation cookies (`flitnix-cont-<grantID>`).
  - **Tier 2 (Mutable Single Files & Direct `/api/files/{id}/download`)**: Advertises `Accept-Ranges: bytes` and emits a strong cross-platform file-metadata ETag (`"flit-<size>-<mtime_ns>-<file_id>"` using device+inode on Unix and `GetFileInformationByHandle` volume+fileIndex on Windows).
  - **Tier 3 (Dynamic Streaming ZIP Archives)**: Preserves `Accept-Ranges: none` for on-the-fly multi-file ZIP responses.
- **RFC 9110 Range Semantics & Mutation Guard**: `shouldUseRangeServeContent` + `guardedRangeSeeker` serve `206 Partial Content` on valid `Range` + strong `If-Range`, return `416 Range Not Satisfiable` (`Content-Range: bytes */<size>`) for out-of-bounds ranges, fall back to a fresh `200 OK` full response (with `Content-Digest` trailer) when `If-Range` is weak or mismatched, support `HEAD` without creating spurious download records, and abort mid-stream via `fileMatchesSnapshot` if the source file mutates or is atomically replaced while reading.
- **Mobile Streaming Sink Resumption (`internal/server/assets/app.js`)**: When saving via File System Access (`showSaveFilePicker`), interrupted downloads automatically retry using `Range` + strong `If-Range` backoff against the open writable file while preserving incremental SHA-256 verification and resetting safely if the server responds `200 OK` with a newer representation.

### 2.12 Browseable Shared-Folder Explorer (`internal/transfer`, `internal/server`)
- **Opaque Per-Item Identities & Zero Path Exposure**: `enumerateFolder` assigns each regular file inside a `SharedSource` a fresh opaque random ID (`SourceItem.ID`) alongside sanitized `RelativePath`, size, and timestamp. Neither `SourceBrowsePage`, `SourceBrowseEntry`, nor HTTP responses expose host filesystem paths.
- **Path-Confined Hierarchy Pagination (`GET /api/sources/{id}/items`)**: Accepts `prefix`, `cursor`, and bounded `limit` (default `200`, max `500`), strictly validating prefixes against traversal segments (`..`, `.`, `\`, NUL), symlinks escaping the root via `withinSourceRoot`, and empty/missing directories. Directories sort alphabetically before files with aggregated item counts and byte totals.
- **Selective Single-File & Multi-File Grants (`POST /api/download-grants`)**: Accepts optional `{ sourceId, itemIds }` selections inside a shared folder. Selecting a single file creates a direct single-file grant (`Archive: false`) supporting HTTP byte-range resumption; selecting multiple items streams an uncompressed ZIP containing only the chosen entries.

### 2.13 Original Modification Timestamp Preservation (`internal/settings`, `internal/transfer`, `internal/server`, `internal/client`)
- **Preference & Schema Migration (`internal/settings`)**: Adds `PreserveModTimes` (default `true`, `"Preserve original file dates"` in Desktop Settings) with forward-compatible schema default preservation (`CurrentSchemaVersion = 2`) and live application to `transfer.Store.SetPreserveModTimes`.
- **Validated Propagation & Crash Persistence**: Accepts optional `lastModifiedMs` (Unix milliseconds; `0` = unspecified, rejecting negative values and future clock skew beyond `MaxModTimeFutureSkew = 7d`) across `POST /api/batches`, `POST /api/uploads`, mobile `File.lastModified`, and Go CLI `client.BuildManifest`. Persisted inside durable `recovery.ItemRecord` journals and HMAC-signed `.meta` sidecars so paused or interrupted transfers keep original timestamps after restarts.
- **Atomic Pre-Publish Application (`os.Chtimes`)**: Both `PartFile.Commit()` (`PUT`) and `Store.CommitResumablePartWithModTime()` (`PATCH`) apply `os.Chtimes` onto the staged `.part` file before atomic hard-link publication so received files never expose a transient receive-time window when appearing in their destination folder.

### 2.14 Device Visibility & Conditional Auto-Approval (`internal/devices`, `internal/settings`, `internal/session`, `internal/transfer`, `internal/server`)
- **Visibility State Machine (`internal/devices/visibility.go`, `internal/settings`)**: Enforces four mutually distinct modes (`VisibilityHidden`, `VisibilityTrustedOnly`, `VisibilityTemporaryEveryone` with 10-minute monotonic auto-revert to the prior restrictive mode, and `VisibilityEveryone`) backed by `CurrentSchemaVersion = 3` persistence. Persisted expired temporary windows never resurrect as open visibility on startup.
- **QR Invitation & Active Session Controls (`internal/session`, `internal/server`)**: Distinguishes explicit QR invitations (`KindQR`), mobile/peer device-session tokens (`KindDevice`), and peer connections from ambient network visibility. Supports pausing/resuming QR invitations (`SetQRPaused`) without tearing down already-issued authorized sessions, or immediately revoking active device sessions (`RevokeByDeviceID`).
- **Conditional Auto-Approval (`internal/devices/policy.go`, `internal/transfer`, `internal/server`)**: Evaluates trusted device transfers against configurable byte caps (`AutoApproveMaxBytes`), executable blocks (`BlockExecutables`), and script blocks (`BlockScripts`) before granting auto-approval, attaching a machine-readable `ApprovalReason` to incoming batches/items so oversized or risky files fall back to manual desktop review.

### 2.15 Six-Digit One-Time Connection Codes (`internal/session/shortcode.go`, `internal/server`)
- **Cryptographically Random Single-Use Codes**: `ShortCodeManager` issues 6-digit numeric codes via `crypto/rand` bound to an active personal transfer session with a 3-minute TTL (`ShortCodeTTL`), rotated cleanly on regeneration and invalidated atomically when redeemed (`POST /api/connect-code`) or when the parent session ends.
- **Abuse Resistance**: Uses constant-time HMAC verification alongside per-IP failed-attempt tracking and temporary lockouts so manual code entry in mobile browsers (`index.html`, `app.js`) remains convenient without weakening session authentication.

### 2.16 Mobile Browser Trusted-Device Pairing & One-Tap Reconnect (`internal/server/assets/device-crypto.js`, `internal/server/device_sessions.go`, `internal/devices`)
- **Plain-HTTP LAN Cryptography (`nacl-fast.min.js` + `sha256.min.js`)**: Bundles pure-JS `tweetnacl@1.0.3` and `js-sha256` so standard mobile browsers on plain HTTP LAN origins (where `crypto.subtle` is unavailable) perform full Ed25519 identity generation, X25519 ephemeral key exchange, 271-byte domain-separated SAS transcript verification, and IndexedDB key/host persistence without requiring a native app or PWA installation.
- **Global Desktop SAS Prompt & One-Tap Reconnect (`POST /api/device-sessions/challenge`, `POST /api/device-sessions/verify`)**: Enables any phone previously paired via the 3-phase SAS flow to reconnect in one tap (or via bookmarkable `#device=<hostId>` URL) using signed Ed25519 challenge-response authentication, subject to visibility policy checks (`VisibilityHidden` denial) and per-IP rate limiting.

### 2.17 Cross-Platform Firewall Diagnostics (`internal/doctor/firewall.go`, `ConnectionDoctorModal.svelte`)
- **Platform-Aware Firewall Probe (`CheckIDFirewallStatus`)**: Adds an 8th Connection Doctor check probing active host firewall status within a strict 1.5s command timeout via `CommandRunner` on Windows (`netsh advfirewall`), Linux (`ufw`, `firewall-cmd`, `nft`, `iptables`), and macOS (`socketfilterfw`).
- **Actionable Remediation**: Surfaces affected TCP/UDP ports (`affectedPort`), copyable remediation commands in `ConnectionDoctorModal.svelte`, and mobile browser reachability tips directly in `index.html`.

### 2.18 Automatic Nearby LAN Discovery (`internal/discovery`, `app.go`)
- **Hybrid mDNS & UDP Multicast (`internal/discovery/mdns_wire.go`, `internal/discovery/service.go`)**: Advertises `_flitnix._tcp.local.` mDNS records and Flitnix UDP multicast packets (`239.255.43.82:43822`) strictly bound to the active non-VPN physical interface reported by `internal/netenv`, avoiding VPN/tunnel leaks and virtual adapters.
- **Privacy & Integrity**: Signs public announcements with the host's Ed25519 key while omitting sensitive internal metadata, switches to unlinkable HMAC-derived trusted probes under `VisibilityTrustedOnly`, stays silent under `VisibilityHidden`, and evicts stale peers after TTL expiration.

### 2.19 Desktop-to-Desktop GUI Sharing & Single-Port TLS Multiplexing (`internal/server/tls_mux.go`, `internal/server/peer_routes.go`, `internal/client/tls.go`, `peer_transfer.go`, `ComputerSharingView.svelte`)
- **Single-Port TLS 1.3 + HTTP Multiplexing (`tlsPeekListener`)**: Peeks the first byte of incoming connections on the unified transfer port (`0x16` TLS ClientHello vs plaintext HTTP) so mobile browsers continue using zero-setup HTTP while desktop-to-desktop peers negotiate TLS 1.3 pinned to each host's Ed25519 X.509 identity certificate (`NewHostIdentityCertificate`, `NewPeerHTTPClient`).
- **GUI Peer Discovery, Pairing & Bidirectional Transfer**: Dedicated **Computer Sharing** tab (`ComputerSharingView.svelte`) lets desktop users discover nearby or manual peers, connect via 6-digit code or interactive TOFU/SAS pairing (`POST /api/peer/challenge`, `POST /api/peer/connect`), stage files and folders (`SelectPeerFiles`, `SelectPeerFolder`), track live progress/speed/ETAs, cancel in-flight jobs, and share bidirectionally without CLI commands.

### 2.20 Real-Time Event Infrastructure (`internal/events`, `internal/server/events_routes.go`, `docs/ADR-001-realtime-events.md`)
- **Hybrid SSE + Wails Events**: Desktop receives real-time events through `events.Hub` bridged to Wails (`runtime.EventsEmit("flitnix:event", ...)`), while personal mobile (`GET /api/events` with `Authorization: Bearer`) and guest browsers (`GET /guest-api/events` with `HttpOnly` cookie) consume `fetch`-based `ReadableStream` Server-Sent Events without exposing credentials in URLs.
- **Reliability & Security**: Enforces same-origin/`Sec-Fetch-Site` checks, session/device revocation checks, 15-minute stream TTLs, bounded queues (`DefaultQueueSize = 64`) with non-blocking progress shedding and `resync` directives, monotonic ID deduplication, and automatic polling fallback.

### 2.21 System Tray, Background Lifecycle & Login Autostart (`internal/tray`, `internal/autostart`, `app.go`, `main.go`)
- **Always-Ready Tray Lifecycle**: Supports `--background` silent startup (`StartHidden`), minimize/close-to-tray interception (`OnBeforeClose` preserving live sessions, HTTP server, discovery, and transfers), single-instance window restoration, explicit quit (`QuitApp`), live visibility switching, Quiet Mode toggle, and graceful headless fallback.
- **Cross-Platform Tray & Autostart**: Uses D-Bus `org.kde.StatusNotifierItem` + `com.canonical.dbusmenu` on Linux, native Win32 `Shell_NotifyIconW` + `PopupMenu` on Windows, Cocoa `NSStatusBar` on macOS, and OS-native login registration (XDG autostart `.desktop`, `HKCU\...\Run`, macOS `LaunchAgent` plist).

### 2.22 Native OS Notifications & Validated Interactive Actions (`internal/notify`)
- **Cross-Platform Notifications**: Dispatches sanitized, bounded alerts via D-Bus `org.freedesktop.Notifications` on Linux, `go-toast/v2` on Windows, and argument-safe `osascript` on macOS.
- **Security & Privacy Controls**: Binds interactive buttons (`Approve`, `Decline`, `Open`, `Open Folder`, `Review Pairing`) to 128-bit single-use opaque action tokens, revalidates device/visibility/quota state at execution time, keeps SAS pairing confirmation strictly inside the app window, masks filenames/senders under `HideNotificationFilenames`, and respects Do Not Disturb (`QuietMode`) plus per-category toggles.

### 2.23 Persistent Personal Transfer History & Retention (`internal/history`, `app_history.go`, `internal/settings`)
- **Durable Metadata Store**: Records completed, failed, canceled, rejected, and discarded incoming, batch, phone download, and computer-sharing transfers into private (`0600`) `<dataDir>/history.jsonl` files separate from Guest Drop Box `audit.jsonl`, while never leaking local filesystem paths to frontend/mobile APIs.
- **Confined Actions & Bounded Retention**: `Open`, `Reveal`, and `Reshare` strictly resolve symlinks and confine received paths inside the effective Flitnix receive directory before launching OS handlers (`xdg-open`/FileManager1, `explorer.exe /select,`, `open -R`). Configurable retention (`HistoryRetentionDays`, default 90 days; `HistoryMaxRecords`, default 5,000) automatically prunes expired metadata without deleting user files on disk.

### 2.24 Encrypted Peer/CLI Transport & Opt-In Local HTTPS (`internal/client`, `internal/server`, `internal/discovery`)
- **Desktop & CLI TLS 1.3**: Desktop-to-Desktop transfers always use TLS 1.3 with Ed25519 host identity verification and persistent TOFU pinning (`known_hosts.json` recording `LastAddress`). The `flitnix send` / `flitnix pair` CLI commands (`ResolveCLITargetAndClient`) upgrade to TLS when the peer advertises it; `--host-id`, an existing pin, or the opt-in `RequireEncryptedTransport` setting force strict verification and refuse plaintext fallback. Plain CLI HTTP remains available when no strict option is set, so local QR/browser transfers keep their zero-handshake path. Pin management (`flitnix known-hosts`, Settings Network) is local state management; `flitnix serve` honours `LocalHTTPSEnabled` and does not read `RequireEncryptedTransport`.
- **Single-Port SNI Multiplexing & Opt-In Local CA HTTPS (`internal/server/local_https.go`, `internal/server/tls_mux.go`)**: Preserves zero-friction plain LAN HTTP for Guest Drop Box QR scans alongside an opt-in Local Root CA (`LocalHTTPSEnabled`) issuing leaf certificates with LAN IP and `flitnix-<host>.local` mDNS SANs (`GET /local-ca.crt`, Export/Remove Local CA in Settings). SNI routing dispatches peer connections to Ed25519 identity certs and browser origins to Local CA certs on port `43821`.

### 2.25 Installable Mobile PWA & Web Share Target (`internal/server/assets/manifest.webmanifest`, `sw.js`, `offline.html`, `routes.go`)
- **Strict Secure App-Shell Service Worker**: Serves `/manifest.webmanifest`, `/sw.js` (`Service-Worker-Allowed: /`, `Cache-Control: no-cache, no-store, must-revalidate`), and `/offline.html`. Caches only static shell assets while explicitly bypassing `/api/*`, `/guest-api/*`, `/guest`, `/sw.js`, `/local-ca.crt`, and authenticated requests.
- **OS Share Sheet Intake (`POST /share-target`)**: Intercepts Web Share Target submissions inside `sw.js` using IndexedDB (`flitnix-share-target`) for direct `File` handle queuing without loading gigabyte-sized videos into RAM, paired with an explicit `#share-target-card` confirmation UI before starting uploads or Quick Text. Honest HTTP vs Android Chrome vs iOS Safari install guidance is surfaced dynamically based on `window.isSecureContext`.

### 2.26 Multi-Recipient Local Sharing Rooms (`internal/guest`, `internal/server/guest_routes.go`, `archive.go`, `grants.go`)
- **Unified Guest Drop Box Modes (`RoomMode`)**: Extends existing Guest Drop Box (`internal/guest/room.go`) rather than creating a separate room engine. Supports `upload_only` (default drop box), `download_only` (host-to-many broadcast), and `two_way` while strictly preserving both independent approval gates (guest join approval AND separate per-upload file approval) and per-guest private folder isolation.
- **Isolated Room Registry & Bounded Download Concurrency**: Each room maintains an isolated `shared *transfer.Registry` preventing personal session leakage. `/guest-api/files`, `/guest-api/sources`, `/guest-api/sources/{id}/items`, `/guest-api/download-grants`, and `/guest-api/downloads/{id}/content` reuse the existing `DownloadGrantStore` and HTTP Range/ZIP streaming pipeline with bounded per-guest (`2`) and per-room (`32`) active concurrency caps.

### 2.27 PIN-Protected, Expiring & Download-Limited Sessions (`internal/session/policy.go`, `internal/server`, `internal/guest`)
- **Salted Constant-Time PIN Verification & Lockout**: Both Personal Sharing (`StartSessionWithConfig`) and Guest Drop Box rooms accept optional 4–32 character PINs hashed with a random 16-byte salt and 10,000 iterative SHA-256 rounds, verified via `subtle.ConstantTimeCompare` and protected by a 5-attempt per-IP rate limiter (`429 Too Many Requests` + `Retry-After`). PINs are never embedded in QR URLs, logs, or SSE events.
- **Custom Hard Expiry & Atomic Download Caps**: Sessions enforce optional hard expiration deadlines regardless of transfer pinning and atomic slot reservation/consumption (`DownloadQuota`) across `/api/download-grants`, `/api/files/{id}/download`, and `/guest-api/download-grants`, supporting 1-time self-destruct shares without breaking resumable `Range` continuations or `HEAD` probes.

### 2.28 Opt-In Trusted Clipboard Synchronization (`internal/clipboard`, `internal/server`, `internal/events`)
- **Strictly Opt-In, Memory-Only & Trusted-Only**: Defaults to `AutoClipboardSync = false`; watcher activates only when explicitly opted in AND an active paired trusted device session exists (stopping immediately on disable, pause, disconnect, or revocation; completely excluded from Guest Drop Box rooms and untrusted QR sessions).
- **Privacy, Safety & Echo Suppression**: Enforces valid UTF-8 and a `64 KiB` maximum size, suppresses echo loops via SHA-256 digest & origin tracking, never persists synced clipboard text to disk or logs, and skips sensitive OS concealed items (`org.nspasteboard.ConcealedType` / `TransientType` on macOS, `ExcludeClipboardContentFromMonitorProcessing` / `CanIncludeInClipboardHistory=0` on Windows, and `x-kde-passwordManagerHint` / `application/x-password` on Linux).

### 2.29 Productivity, UX & Transfer Optimization (`internal/preview`, `internal/transfer/{conflict,organize,ratelimit}.go`, `internal/schedule`, `share_coalesce.go`)
- **Non-Blocking Previews & Conflict Policies**: `internal/preview` validates MIME/dimensions (`<=16384px`, `<=100MP`, `<=50 MiB`), caches bounded thumbnails in a 256-entry / 32 MiB LRU, and serves sandboxed range previews without blocking uploads. Conflict resolution runs size + SHA-256 preflight only when `skip_identical`/`ask` is active while `keep_both` remains zero-overhead default.
- **Adaptive Concurrency & Direct Media Organization**: `transfer.Coordinator` tracks per-session `map[string]*activeLease` leases with adaptive stream caps (up to 4 small-file streams, 2 medium, 1 large sequential) and item-level Pause/Resume/Reorder/Prioritize. `Store.OpenPartOrganized` writes `.part` files directly into `SanitizeName`-validated, symlink-checked organization folders (`flat`, `by_device`, `by_type`, `by_date`) for atomic commits without post-transfer copying.
- **Zero-Overhead Rate Limiting, Scheduling & OS Share Coalescing**: `transfer.BandwidthController` returns raw readers/writers with zero allocations when Unlimited (`0 B/s`) and scales rolling stall windows automatically when throttled (`~512 KB/s`). `internal/schedule` persists local desktop-to-desktop scheduled transfers executed under full TLS 1.3 + approval security. `shareBatchCoalescer` merges multi-file Windows SendTo/Explorer and macOS Finder Quick Action launches via `ExtractSharePaths`, while mobile assets load `system`/`light`/`dark` themes, `frontend/src/locales/en.json` strings, and in-memory category/search filters.

### 2.30 Optional WebRTC & Self-Hosted Relay Mode (`internal/remote`, `cmd/flitnix-relay`, `app_remote.go`, `internal/server/assets/remote-webrtc.js`)
- **Zero-Overhead LAN Preservation & Strict Opt-In**: `RemoteModeEnabled` defaults to `false` (`internal/settings`), keeping all normal LAN HTTP/TLS transfers on their untouched direct paths with zero WebRTC or ICE overhead when disabled. Never auto-selects third-party STUN/TURN infrastructure (`ValidateAndNormalize` rejects implicit defaults; `MetadataDisclosureText` explicitly documents signaling/TURN IP & room-ID metadata visibility while confirming relays never store files).
- **End-to-End Authenticated Tunnel (`webrtc.go`, `crypto.go`, `tunnel.go`, `signaling.go`)**: Establishes Pion WebRTC `DataChannel` sessions over DTLS, binds WebSocket signaling envelopes with Ed25519 signatures, room-secret HMAC, and `ReplayCache` anti-replay protection, and layers an `E2ESession` (ephemeral X25519 + XSalsa20-Poly1305 authenticated key exchange bound to both endpoints' DTLS SDP fingerprints and room secret with 6-digit SAS verification and Trusted Device identity enforcement). `TunnelMux` multiplexes allowlisted `/api/*`, `/guest-api/*`, and health routes over the encrypted channel so mobile/desktop fallback reuses existing session, grant, and resumable transfer handlers.
- **Self-Hosted Relay Binary & Diagnostics (`cmd/flitnix-relay`, `internal/doctor`)**: Standalone stateless signaling and optional UDP STUN/TURN relay (`github.com/pion/turn/v4`) supporting optional Bearer auth tokens, bounded room/peer limits, and optional TLS. Connection Doctor surfaces an `open_remote_settings` action when AP/client isolation blocks local LAN reachability, and the mobile PWA offers manual opt-in WebRTC fallback via `remote-webrtc.js`.

### 2.31 Watch Folders & Incremental Folder Synchronization (`internal/sync`, `internal/server/sync_routes.go`, `app_sync.go`)
- **Explicit Opt-In, Confinement & Safety**: `internal/sync` monitors only user-registered local folders using `fsnotify` with bounded debounce queues (`500ms`), `EchoGuard` transfer-loop suppression, `HashCache` incremental SHA-256 computation, and `IsIgnoredSyncName` exclusion of temporary `.part`/`.meta` files. `CanonicalizeRoot` and `ConfinePath` strictly confine all reads/writes inside the canonical root and refuse symlink escapes or traversal.
- **Reused Resumable Engine & Non-Destructive Sync**: Pairs communicate strictly over mutual TLS 1.3 trusted desktop sessions (`PeerTransport` in `internal/sync/transport.go` implemented via `appPeerSyncTransport`) exchanging manifests at `POST /api/sync/diff` and fetching deltas via `GET /api/sync/file` or uploading via existing resumable chunked endpoints (`OpenPartDirectRelative`, `SetUploadTargetDir`, `X-Flitnix-Sync-Folder-ID`), preserving SHA-256 verification and atomic publication while yielding to manual transfers (`yieldActive`). Defaults to one-way non-destructive updates; two-way deletion requires separate explicit `TwoWayDeleteAuthorized` consent and refuses silent deletes.

### 2.32 Consent-Based Media Compression & Compatibility (`internal/media`, `app_media.go`, `internal/server/assets/media-optimize.js`)
- **Strict `Original Quality` Default**: Optimization is disabled by default (`PresetOriginal`), leaving standard LAN transfers on their byte-identical zero-copy path with no temporary copies or conversion latency.
- **Capabilities Probing, Warnings & Bounded Temp Storage**: `ProbeCapabilities` inspects real host support (pure-Go JPEG/PNG decode/resize/encode plus `ffmpeg`/`magick`/`sips` for HEIC and `Share-Ready 1080p` video when installed; never claims unsupported formats are converted). Before sending, desktop (`PersonalTransferView.svelte`) and mobile (`media-optimize.js`) surface estimated output size, savings percentage, output resolution/format, quality-loss notice, and EXIF/metadata stripping warnings, converting non-destructively into bounded temp storage cleaned up after sharing/cancellation.

### 2.33 Floating Mini Drop-Zone Mode & Find My Device Ping (`app_compact.go`, `internal/server/ping_alert.go`)
- **Mini Drop Mode (`app_compact.go`, `App.svelte`)**: Toggles an optional compact floating desktop window (`340x360`, optional Always-on-Top) while saving and restoring exact pre-compact window dimensions and screen position (`EnterCompactMode`, `ExitCompactMode`, `ToggleCompactMode`) and retaining drag-and-drop file sharing with one-click return to full mode.
- **Find My Device Ping (`ping_alert.go`, `TrustedDevicesView.svelte`, `app.js`)**: Provides bi-directional desktop <-> connected phone ping alerts via `TypeDevicePingAlert` SSE events and `POST /api/ping-alert`, guarded by `PingRateLimiter` (`DefaultPingCooldown = 5s`, returning `429` + `Retry-After`), mute toggles (`SetPingAlertsMuted`), and honest mobile browser audio/vibration handling requiring prior user gesture.






