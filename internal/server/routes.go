package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itsyamin/flitnix/internal/clipboard"
	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/preview"
	"github.com/itsyamin/flitnix/internal/session"
	flitsync "github.com/itsyamin/flitnix/internal/sync"
	"github.com/itsyamin/flitnix/internal/textmsg"
	"github.com/itsyamin/flitnix/internal/transfer"
)

// newRouter builds the full HTTP router.
//
// Page routes (unauthenticated):
//
//	/             GET/HEAD  the embedded phone webpage
//	/healthz      GET/HEAD  JSON health response
//	/static/<f>   GET/HEAD  embedded stylesheet / script / other assets
//	anything else           404 JSON error
//
// API routes (Bearer authenticated, present only when services != nil):
//
//	POST /api/uploads                 phone declares an incoming file
//	GET  /api/uploads/{id}            phone polls one of its own uploads
//	PUT  /api/uploads/{id}/content    phone streams the approved body
//	POST /api/batches                phone declares an ordered batch
//	GET  /api/batches/{id}           phone polls its own batch
//	DELETE /api/batches/{id}/items/{itemID}
//	                                 phone withdraws one batch item
//	PUT  /api/batches/{batchID}/items/{itemID}/content
//	                                 phone streams one approved item
//	GET  /api/files                   lists the desktop-shared files
//	GET  /api/files/{id}/download     streams one shared file
//
// Method handling is delegated to ServeMux's method-prefixed patterns: a
// method mismatch on a registered path yields 405 with an Allow header, and
// a GET registration also serves HEAD (the body is stripped by net/http).
// Everything below /api/ that is unknown yields 404 within the API router.
// With a nil Services every /api/ path answers 404 (page-only server).
func newRouter(services *Services, stall, downloadStall time.Duration, grants *DownloadGrantStore) http.Handler {
	return newRouterWithOptions(services, stall, downloadStall, grants, nil, false)
}

func newRouterWithShutdown(services *Services, stall, downloadStall time.Duration, grants *DownloadGrantStore, shutdownCh <-chan struct{}) http.Handler {
	return newRouterWithOptions(services, stall, downloadStall, grants, shutdownCh, false)
}

func newRouterWithOptions(services *Services, stall, downloadStall time.Duration, grants *DownloadGrantStore, shutdownCh <-chan struct{}, localHTTPSActive bool) http.Handler {
	index, err := pageAssets.ReadFile("assets/index.html")
	if err != nil {
		panic("server: embedded assets missing: " + err.Error())
	}
	assetsRoot, err := fs.Sub(pageAssets, "assets")
	if err != nil {
		panic("server: embedded assets unusable: " + err.Error())
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", serveHome(index))
	mux.HandleFunc("/healthz", serveHealth)
	mux.HandleFunc("/ping", handleDiagnosticsPing(services))
	mux.HandleFunc("/static/", serveStatic(assetsRoot))
	if manifestBytes, mErr := pageAssets.ReadFile("assets/manifest.webmanifest"); mErr == nil {
		mux.HandleFunc("/manifest.webmanifest", serveAssetBytes("application/manifest+json; charset=utf-8", "no-cache", "", manifestBytes))
	}
	if swBytes, swErr := pageAssets.ReadFile("assets/sw.js"); swErr == nil {
		mux.HandleFunc("/sw.js", serveAssetBytes("application/javascript; charset=utf-8", "no-cache, no-store, must-revalidate", "/", swBytes))
	}
	if offlineBytes, offErr := pageAssets.ReadFile("assets/offline.html"); offErr == nil {
		mux.HandleFunc("/offline.html", serveAssetBytes("text/html; charset=utf-8", "no-cache", "", offlineBytes))
	}
	mux.HandleFunc("/share-target", handleShareTargetFallback)

	guestIndex, err := pageAssets.ReadFile("assets/guest.html")
	if err == nil && len(guestIndex) > 0 {
		mux.HandleFunc("GET /guest", serveHome(guestIndex))
	} else {
		mux.HandleFunc("GET /guest", serveHome(index))
	}

	mux.HandleFunc("/", serveNotFound)

	if services == nil {
		// Stages before the transfer endpoints keep deterministic page-only
		// semantics: no API surface, everything under /api/ is a 404.
		mux.HandleFunc("/api/", serveNotFound)
		mux.HandleFunc("/guest-api/", serveNotFound)
	} else {
		if localHTTPSActive && services.LocalHTTPS != nil {
			mux.HandleFunc("GET /local-ca.crt", handleLocalCACertDownload(services))
		}
		// The whole API router sits behind one session check, so unknown
		// /api/* paths and method mismatches are answered only after
		// authentication; a token holder learns nothing about the
		// endpoint set without a live session either way.
		mux.HandleFunc("POST /api/connect-code", handleConnectCode(services))
		devLimiter := newDeviceSessionLimiter()
		peerStore := newPeerChallengeStore()
		mux.HandleFunc("POST /api/device-sessions/challenge", handleDeviceSessionChallenge(services, devLimiter))
		mux.HandleFunc("POST /api/device-sessions/verify", handleDeviceSessionVerify(services, devLimiter))
		mux.HandleFunc("POST /api/peer/challenge", handlePeerChallenge(services, devLimiter, peerStore))
		mux.HandleFunc("POST /api/peer/connect", handlePeerConnect(services, devLimiter, peerStore))
		api := newAPIMux(services, stall, grants, shutdownCh)
		mux.Handle("/api/", requireSession(services, api.ServeHTTP))
		downloadHandler := serveArchiveDownload(services, grants, downloadStall)
		mux.HandleFunc("GET /api/downloads/{id}", downloadHandler)
		mux.HandleFunc("HEAD /api/downloads/{id}", downloadHandler)
		mux.HandleFunc("GET /api/downloads/{id}/content", downloadHandler)
		mux.HandleFunc("HEAD /api/downloads/{id}/content", downloadHandler)
		mux.HandleFunc("GET /api/archive-downloads/{id}", downloadHandler)
		mux.HandleFunc("HEAD /api/archive-downloads/{id}", downloadHandler)

		if services.GuestManager != nil {
			guestAPI := newGuestAPIMux(services, stall, downloadStall, grants, shutdownCh)
			mux.Handle("/guest-api/", guestAPI)
		} else {
			mux.HandleFunc("/guest-api/", serveNotFound)
		}
	}
	allowedMDNSHost := ""
	if services != nil && services.HostIdentity != nil {
		allowedMDNSHost = LocalMDNSHost(services.HostIdentity.HostID)
	}
	return securityMiddlewareWithHost(mux, allowedMDNSHost)
}

// parseHostPort safely parses an HTTP Host authority string into host and port.
// It strictly validates square bracket formatting for IPv6 literals and rejects
// malformed syntax (e.g. unclosed brackets, extra colons, invalid ports).
func parseHostPort(raw string) (host string, port string, isBracketed bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false, errors.New("empty host")
	}

	// Case 1: Bracketed host (IPv6 literal, e.g. [2001:db8::1] or [2001:db8::1]:43821)
	if strings.HasPrefix(s, "[") {
		closeIdx := strings.Index(s, "]")
		if closeIdx == -1 {
			return "", "", true, errors.New("missing closing bracket in host")
		}
		if strings.Count(s, "[") != 1 || strings.Count(s, "]") != 1 {
			return "", "", true, errors.New("invalid bracket syntax in host")
		}
		inside := s[1:closeIdx]
		if inside == "" {
			return "", "", true, errors.New("empty bracketed host")
		}
		host = inside
		remainder := s[closeIdx+1:]
		if remainder != "" {
			if !strings.HasPrefix(remainder, ":") {
				return "", "", true, errors.New("unexpected characters after closing bracket")
			}
			portStr := remainder[1:]
			if portStr == "" {
				return "", "", true, errors.New("empty port after colon")
			}
			p, perr := strconv.Atoi(portStr)
			if perr != nil || p < 1 || p > 65535 {
				return "", "", true, fmt.Errorf("invalid port %q", portStr)
			}
			port = portStr
		}
		return host, port, true, nil
	}

	// Case 2: Unbracketed host. Must not contain rogue brackets.
	if strings.ContainsAny(s, "[]") {
		return "", "", false, errors.New("invalid bracket in unbracketed host")
	}

	// If it contains a colon, it could be IPv4 host:port or unbracketed IPv6
	if strings.Contains(s, ":") {
		h, p, splitErr := net.SplitHostPort(s)
		if splitErr == nil {
			if p != "" {
				portNum, perr := strconv.Atoi(p)
				if perr != nil || portNum < 1 || portNum > 65535 {
					return "", "", false, fmt.Errorf("invalid port %q", p)
				}
			}
			return h, p, false, nil
		}
		// If SplitHostPort fails, check if entire string is an unbracketed IPv6 literal
		if addr, perr := netip.ParseAddr(s); perr == nil && addr.Is6() {
			return s, "", false, nil
		}
		return "", "", false, splitErr
	}

	return s, "", false, nil
}

// isAllowedHost validates that the request Host header matches an IPv4/IPv6
// address, localhost, or RFC 2606 test domains (for httptest). Any arbitrary
// DNS hostname is rejected to prevent DNS rebinding attacks.
func isAllowedHost(hostHeader string) bool {
	return isAllowedHostWithMDNS(hostHeader, "")
}

func isAllowedHostWithMDNS(hostHeader, allowedMDNSHost string) bool {
	host, _, isBracketed, err := parseHostPort(hostHeader)
	if err != nil || host == "" {
		return false
	}

	// Strip IPv6 zone index if present (e.g. fe80::1%eth0 or fe80::1%25eth0)
	cleanHost := host
	hasZone := false
	if zoneIdx := strings.Index(cleanHost, "%"); zoneIdx != -1 {
		hasZone = true
		cleanHost = cleanHost[:zoneIdx]
	}

	// Check if valid IP literal
	if addr, perr := netip.ParseAddr(cleanHost); perr == nil {
		if isBracketed && !addr.Is6() {
			// RFC 3986 specifies brackets only for IPv6 literals
			return false
		}
		if hasZone && !addr.Is6() {
			// Zone identifier is only valid on IPv6
			return false
		}
		return true
	}

	// Hostnames cannot be bracketed or contain zone identifiers
	if isBracketed || hasZone {
		return false
	}

	// Allowed test/local domain names for development and automated testing
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	if lower == "example.com" || strings.HasSuffix(lower, ".example.com") || strings.HasSuffix(lower, ".test") {
		return true
	}
	if allowedMDNSHost != "" && lower == strings.ToLower(allowedMDNSHost) {
		return true
	}

	return false
}

// equalHostPort compares two Host authority strings (e.g. from Origin and Host headers),
// accounting for IPv6 normalization, bracket syntax, and case-insensitivity.
func equalHostPort(h1, h2 string) bool {
	host1, port1, _, err1 := parseHostPort(h1)
	host2, port2, _, err2 := parseHostPort(h2)
	if err1 != nil || err2 != nil {
		return strings.EqualFold(h1, h2)
	}

	if port1 != port2 {
		return false
	}

	c1 := host1
	if idx := strings.Index(c1, "%"); idx != -1 {
		c1 = c1[:idx]
	}
	c2 := host2
	if idx := strings.Index(c2, "%"); idx != -1 {
		c2 = c2[:idx]
	}

	ip1, err1 := netip.ParseAddr(c1)
	ip2, err2 := netip.ParseAddr(c2)
	if err1 == nil && err2 == nil {
		if ip1.Is4In6() {
			ip1 = ip1.Unmap()
		}
		if ip2.Is4In6() {
			ip2 = ip2.Unmap()
		}
		return ip1 == ip2
	}

	return strings.EqualFold(host1, host2)
}

// securityMiddleware sets defensive HTTP response headers, rejects requests
// with untrusted Host headers (DNS rebinding), and rejects cross-origin state-changing
// requests (CSRF via Sec-Fetch-Site, Origin, or Referer).
func securityMiddleware(next http.Handler) http.Handler {
	return securityMiddlewareWithHost(next, "")
}

func securityMiddlewareWithHost(next http.Handler, allowedMDNSHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; worker-src 'self'; manifest-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'; form-action 'self'")

		if !isAllowedHostWithMDNS(r.Host, allowedMDNSHost) {
			writeError(w, http.StatusBadRequest, "invalid host header")
			return
		}

		// Cross-origin defense for state-changing operations
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				writeError(w, http.StatusForbidden, "cross-origin request forbidden")
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" {
				if origin == "null" {
					writeError(w, http.StatusForbidden, "cross-origin request forbidden")
					return
				}
				u, err := url.Parse(origin)
				if err != nil || u.Host == "" || !equalHostPort(u.Host, r.Host) {
					writeError(w, http.StatusForbidden, "cross-origin request forbidden")
					return
				}
			} else if referer := r.Header.Get("Referer"); referer != "" {
				u, err := url.Parse(referer)
				if err != nil || u.Host == "" || !equalHostPort(u.Host, r.Host) {
					writeError(w, http.StatusForbidden, "cross-origin request forbidden")
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

// newAPIMux registers the transfer endpoints. Authentication is applied at
// the /api/ boundary by newRouter, so nothing reaches these handlers
// without an authenticated session in the request context.
func newAPIMux(services *Services, stall time.Duration, grants *DownloadGrantStore, shutdownCh <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	pinLimiter := newPINLimiter()
	gate := func(fn http.HandlerFunc) http.Handler {
		return requirePINUnlocked(services, fn)
	}
	// The event stream exposes transfer metadata, so it is subject to the same
	// PIN gate as the file and grant endpoints. Status/verify stay outside it.
	mux.Handle("GET /api/events", gate(handlePersonalEvents(services, shutdownCh)))
	mux.Handle("GET /api/session-info", gate(handleSessionInfo(services)))
	mux.HandleFunc("GET /api/pin/status", handleSessionPINStatus(services))
	mux.HandleFunc("POST /api/pin/verify", handleSessionPINVerify(services, pinLimiter))
	mux.Handle("POST /api/uploads", gate(handleUploadDeclare(services, stall)))
	mux.Handle("GET /api/uploads/{id}", gate(handleUploadStatus(services)))
	mux.Handle("HEAD /api/uploads/{id}/content", gate(handleUploadHead(services)))
	mux.Handle("PATCH /api/uploads/{id}/content", gate(handleUploadPatch(services, stall)))
	mux.Handle("PUT /api/uploads/{id}/content", gate(handleUploadContent(services, stall)))
	mux.Handle("PUT /api/uploads/{id}/thumb", gate(handleUploadThumbUpload(services)))
	mux.Handle("GET /api/uploads/{id}/thumb", gate(handleUploadThumbGet(services)))
	mux.Handle("POST /api/batches/preflight", gate(handleBatchPreflight(services)))
	mux.Handle("POST /api/batches", gate(handleBatchCreate(services)))
	mux.Handle("GET /api/batches/{id}", gate(handleBatchStatus(services)))
	mux.Handle("GET /api/queue", gate(handleQueueStatus(services)))
	mux.Handle("POST /api/queue/pause", gate(handleQueuePause(services)))
	mux.Handle("POST /api/queue/resume", gate(handleQueueResume(services)))
	mux.Handle("POST /api/batches/{id}/pause", gate(handleBatchPause(services)))
	mux.Handle("POST /api/batches/{id}/resume", gate(handleBatchResume(services)))
	mux.Handle("POST /api/batches/{id}/prioritize", gate(handleBatchPrioritize(services)))
	mux.Handle("POST /api/batches/{id}/reorder", gate(handleBatchReorder(services)))
	mux.Handle("POST /api/batches/{id}/items/{itemID}/pause", gate(handleBatchItemPause(services)))
	mux.Handle("POST /api/batches/{id}/items/{itemID}/resume", gate(handleBatchItemResume(services)))
	mux.Handle("POST /api/batches/{id}/items/{itemID}/prioritize", gate(handleBatchItemPrioritize(services)))
	mux.Handle("DELETE /api/batches/{id}/items/{itemID}", gate(handleBatchItemCancel(services)))
	mux.Handle("HEAD /api/batches/{batchID}/items/{itemID}/content", gate(handleBatchHead(services)))
	mux.Handle("PATCH /api/batches/{batchID}/items/{itemID}/content", gate(handleBatchPatch(services, stall)))
	mux.Handle("PUT /api/batches/{batchID}/items/{itemID}/content", gate(handleBatchContent(services, stall)))
	mux.Handle("PUT /api/batches/{batchID}/items/{itemID}/thumb", gate(handleBatchItemThumbUpload(services)))
	mux.Handle("GET /api/batches/{batchID}/items/{itemID}/thumb", gate(handleBatchItemThumbGet(services)))
	mux.Handle("GET /api/files", gate(serveFilesList(services)))
	mux.Handle("GET /api/files/{id}/download", gate(serveFileDownload(services, grants, stall)))
	mux.Handle("GET /api/files/{id}/thumb", gate(serveFileThumb(services)))
	mux.Handle("GET /api/files/{id}/preview", gate(serveFilePreview(services)))
	mux.Handle("GET /api/sources", gate(serveSourcesList(services)))
	mux.Handle("GET /api/sources/{id}/items", gate(serveSourceItems(services)))
	mux.Handle("POST /api/download-grants", gate(createDownloadGrant(services, grants)))
	mux.Handle("GET /api/download-progress/{id}", gate(serveDownloadProgress(services, grants)))
	mux.Handle("POST /api/text", gate(handleTextMessageSend(services)))
	mux.Handle("GET /api/text", gate(handleTextMessageList(services)))
	mux.Handle("GET /api/clipboard", gate(handleClipboardGet(services)))
	mux.Handle("POST /api/clipboard", gate(handleClipboardPush(services)))
	mux.Handle("POST /api/sync/diff", gate(handleSyncDiff(services)))
	mux.Handle("GET /api/sync/file", gate(handleSyncFileGet(services)))
	mux.Handle("POST /api/ping-alert", gate(handlePingAlert(services)))
	mux.HandleFunc("GET /api/diagnostics/ping", handleDiagnosticsPing(services))
	mux.HandleFunc("POST /api/diagnostics/ping", handleDiagnosticsPing(services))

	// Trusted Devices Pairing & Management Endpoints (behind requireSession)
	mux.Handle("POST /api/pair/challenge", gate(handlePairChallenge(services)))
	mux.Handle("POST /api/pair/reveal", gate(handlePairReveal(services)))
	mux.Handle("POST /api/pair/request", gate(handlePairRequest(services)))
	mux.Handle("POST /api/pair/rearm", gate(handlePairRearm(services)))
	mux.Handle("POST /api/auth/challenge", gate(handleAuthChallenge(services)))
	mux.Handle("GET /api/devices", gate(handleDevicesList(services)))
	mux.Handle("DELETE /api/devices/{id}", gate(handleDeviceRemove(services)))
	mux.Handle("PUT /api/devices/{id}/auto-approve", gate(handleDeviceSetAutoApprove(services)))
	mux.Handle("PUT /api/devices/{id}/policy", gate(handleDeviceSetPolicy(services)))
	mux.Handle("GET /api/visibility", gate(handleVisibilityGet(services)))

	return mux
}

const pinUnlockCookieName = "flitnix-pin-unlock"

func isRequestPINUnlocked(r *http.Request, sess *session.Session) bool {
	if sess == nil || !sess.PINRequired() {
		return true
	}
	if c, err := r.Cookie(pinUnlockCookieName); err == nil && c.Value != "" {
		return sess.ValidatePINUnlock(c.Value)
	}
	return false
}

func requirePINUnlocked(svcs *Services, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess != nil && !isRequestPINUnlocked(r, sess) {
			writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
			return
		}
		next(w, r)
	})
}

func handleSessionPINStatus(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		maxDL, compDL, remDL := sess.DownloadQuotaStats()
		resp := map[string]any{
			"pinRequired":        sess.PINRequired(),
			"pinUnlocked":        isRequestPINUnlocked(r, sess),
			"expiresAt":          sess.ExpiresAt(),
			"maxDownloads":       maxDL,
			"completedDownloads": compDL,
			"remainingDownloads": remDL,
		}
		if hard := sess.HardExpiresAt(); !hard.IsZero() {
			resp["hardExpiresAt"] = hard
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleSessionInfo(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hints := SessionHints{
			Theme:           "system",
			Locale:          "system",
			ConflictPolicy:  string(transfer.ConflictKeepBoth),
			Concurrency:     transfer.DefaultConcurrentStreams,
			ConcurrencyMode: transfer.ConcurrencyAuto,
		}
		if svcs != nil && svcs.SessionHints != nil {
			hints = svcs.SessionHints()
		} else if svcs != nil {
			if svcs.Transfers != nil {
				hints.ConflictPolicy = string(svcs.Transfers.ConflictPolicy())
			}
			if svcs.Coordinator != nil {
				hints.ConcurrencyMode, hints.Concurrency = svcs.Coordinator.ConcurrencyConfig()
			}
		}
		writeJSON(w, http.StatusOK, hints)
	}
}

func handleBatchPreflight(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Transfers == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		policy := svcs.Transfers.ConflictPolicy()
		if policy == transfer.ConflictKeepBoth || policy == transfer.ConflictOverwrite {
			writeJSON(w, http.StatusOK, map[string]any{
				"policy":     string(policy),
				"duplicates": []any{},
			})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBatchMetadataBytes))
		if err != nil || len(body) > maxBatchMetadataBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "preflight payload too large")
			return
		}
		var req struct {
			Kind     transfer.BatchKind `json:"kind"`
			RootName string             `json:"rootName"`
			Items    []struct {
				DisplayName  string `json:"displayName"`
				RelativePath string `json:"relativePath"`
				Size         int64  `json:"size"`
				SHA256       string `json:"sha256"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid preflight JSON")
			return
		}
		type dupEntry struct {
			Index       int    `json:"index"`
			DisplayName string `json:"displayName"`
			Exists      bool   `json:"exists"`
			Identical   bool   `json:"identical"`
		}
		var dups []dupEntry
		store := svcs.Transfers.Store()
		orgRule := svcs.Transfers.OrganizationRule()
		devName := sessionDeviceDisplayName(svcs, sess, r.Header.Get("X-Flitnix-Device-ID"))
		now := svcs.now()
		for i, it := range req.Items {
			root := ""
			rel := ""
			name := it.DisplayName
			orgSubdir := ""
			if req.Kind == transfer.BatchKindFolder {
				root = req.RootName
				rel = it.RelativePath
				if orgRule == transfer.OrgByDevice || orgRule == transfer.OrgByDate {
					orgSubdir = transfer.OrganizationSubdir(orgRule, name, devName, 0, now)
				}
			} else if orgRule != transfer.OrgFlat {
				orgSubdir = transfer.OrganizationSubdir(orgRule, name, devName, 0, now)
			}
			res, derr := store.CheckDuplicateInSubdir(orgSubdir, root, rel, name, it.SHA256, it.Size)
			if derr == nil && res.Exists && !res.UnsafeTarget {
				dups = append(dups, dupEntry{
					Index:       i,
					DisplayName: name,
					Exists:      res.Exists,
					Identical:   res.Identical,
				})
			}
		}
		if dups == nil {
			dups = []dupEntry{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"policy":     string(policy),
			"duplicates": dups,
		})
	}
}

func sessionDeviceDisplayName(svcs *Services, sess *session.Session, explicitDevID string) string {
	if svcs != nil && svcs.Devices != nil {
		id := explicitDevID
		if id == "" && sess != nil {
			id = sess.DeviceID()
		}
		if id != "" {
			if dev, ok := svcs.Devices.Get(id); ok && strings.TrimSpace(dev.Name) != "" {
				return dev.Name
			}
		}
	}
	return "Phone"
}

func handleSessionPINVerify(svcs *Services, limiter *deviceSessionLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ip := clientIPFromRequest(r)
		if allowed, retryAfter := limiter.checkAllowed(ip); !allowed {
			writeRateLimit(w, retryAfter)
			return
		}
		var req struct {
			Pin string `json:"pin"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid PIN payload")
			return
		}
		if !sess.VerifyPIN(req.Pin) {
			limiter.recordFailure(ip)
			if allowed, retryAfter := limiter.checkAllowed(ip); !allowed {
				writeRateLimit(w, retryAfter)
				return
			}
			writeErrorCode(w, http.StatusForbidden, "Incorrect PIN", "invalid_pin")
			return
		}
		limiter.clear(ip)
		proof, err := sess.IssuePINUnlock()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not create unlock session")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     pinUnlockCookieName,
			Value:    proof,
			Path:     "/api/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   r.TLS != nil,
		})
		writeJSON(w, http.StatusOK, map[string]any{"unlocked": true})
	}
}

func handleLocalCACertDownload(services *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if services == nil || services.LocalHTTPS == nil || services.HostIdentity == nil {
			serveNotFound(w, r)
			return
		}
		pemBytes, _, err := services.LocalHTTPS.CACertPEM(services.HostIdentity.HostID)
		if err != nil || len(pemBytes) == 0 {
			writeError(w, http.StatusNotFound, "local CA certificate unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="flitnix-local-ca.crt"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pemBytes)
	}
}

func handleDiagnosticsPing(services *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if services != nil {
			services.RecordContact("ping")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":    "ok",
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
	}
}

// ---- request authentication ----

// bearerPrefix is the required form of the Authorization header. The token
// value travels only between phone and desktop; it is never logged and
// never appears in URLs.
const bearerPrefix = "Bearer "

type sessCtxKey struct{}

// requireSession authenticates the request's Bearer token with the session
// manager and stores the authenticated *session.Session in the request
// context for the handler. Any failure (missing, malformed, unknown,
// expired, revoked) answers 401 with a deliberately generic message so the
// response never reveals why a token is dead. Only the authenticated handler
// sees the session; failures here never log any token material.
func requireSession(svcs *Services, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		auth = strings.TrimSpace(auth)
		if !strings.HasPrefix(auth, bearerPrefix) {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		token := auth[len(bearerPrefix):]
		token = strings.TrimSpace(token)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		sess, err := svcs.Sessions.Validate(token)
		if err != nil {
			// The message stays generic. The machine-readable code lets the
			// phone page tell a session that really ended (expired or
			// revoked) from a token it never had; it exposes nothing about
			// the token itself and is only produced for a token that was
			// once valid.
			writeUnauthorized(w, err)
			return
		}
		svcs.RecordContact("api")
		next(w, r.WithContext(context.WithValue(r.Context(), sessCtxKey{}, sess)))
	})
}

// sessionFrom returns the authenticated session requireSession placed in the
// request context, or nil for unauthenticated requests.
func sessionFrom(r *http.Request) *session.Session {
	s, _ := r.Context().Value(sessCtxKey{}).(*session.Session)
	return s
}

// ---- transfer diagnostics ----

// diagnose is the nil-safe sink for transfer-lifecycle diagnostics. Call
// sites pass opaque short identifiers only; when no hook is configured the
// diagnostic is dropped.
func diagnose(svcs *Services, format string, args ...any) {
	if svcs == nil || svcs.Diagnose == nil {
		return
	}
	svcs.Diagnose(format, args...)
}

// shortKey bounds a session key to its leading prefix: keys are internal
// values, and they reach a log only in shortened form.
func shortKey(key string) string {
	if len(key) <= 8 {
		return key
	}
	return key[:8]
}

// shortID bounds an opaque record identifier for diagnostics output.
func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// diagMilestoneMinBytes is the declared size above which quarter-mark
// progress lines are written. Smaller items are described by their
// claim/done lines alone, so a batch of many small files stays quiet.
const diagMilestoneMinBytes = 1024 * 1024

// classifyStreamFailure names the cause of a failed content stream for
// diagnostics. It deliberately never returns the raw error, which embeds
// the file's display name. A client disconnect surfaces through the
// request context once the server has observed the dropped connection;
// otherwise the body's own verdict (short, oversized, canceled) or a
// connection read-deadline firing names the cause.
func classifyStreamFailure(r *http.Request, err error) string {
	if r.Context().Err() != nil {
		return "client_disconnect"
	}
	switch {
	case errors.Is(err, transfer.ErrSizeExceeded):
		return "size_exceeded"
	case errors.Is(err, transfer.ErrTruncated):
		return "truncated"
	case errors.Is(err, transfer.ErrCanceled):
		return "canceled"
	case isReadTimeout(err):
		return "stall"
	default:
		return "server_error"
	}
}

// isReadTimeout reports whether err is a connection read deadline firing —
// the stall watchdog's cut, not an ordinary read fault.
func isReadTimeout(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// ---- transfer-stall deadlines ----

// stallBodyReader wraps an upload body with a rolling read deadline: it
// extends the read deadline by the stall window on first read and then at
// most once per min(250 ms, stall/4). A sender that keeps pushing bytes is
// never cut; one that stalls inside the request stream is.
// Setting the deadline is best effort (see the package timeout policy).
type stallBodyReader struct {
	io.ReadCloser
	rc         *http.ResponseController
	stall      time.Duration // <= 0 disables
	lastExtend time.Time
}

func effectiveUploadStream(svcs *Services, ctx context.Context, r io.ReadCloser, baseStall time.Duration) (io.ReadCloser, time.Duration) {
	if svcs == nil || svcs.Bandwidth == nil {
		return r, baseStall
	}
	lim := svcs.Bandwidth.UploadLimitBps()
	if lim <= 0 {
		return r, baseStall
	}
	return svcs.Bandwidth.WrapUploadReader(ctx, r), transfer.EffectiveStallTimeout(baseStall, lim)
}

func effectiveDownloadStall(svcs *Services, baseStall time.Duration) time.Duration {
	if svcs == nil || svcs.Bandwidth == nil {
		return baseStall
	}
	return transfer.EffectiveStallTimeout(baseStall, svcs.Bandwidth.DownloadLimitBps())
}

func stallRefreshInterval(stall time.Duration) time.Duration {
	const maxRefresh = 250 * time.Millisecond
	if stall <= 0 {
		return maxRefresh
	}
	if quarter := stall / 4; quarter < maxRefresh {
		return quarter
	}
	return maxRefresh
}

func (b *stallBodyReader) Read(p []byte) (int, error) {
	if b.stall > 0 {
		now := time.Now()
		if b.lastExtend.IsZero() || now.Sub(b.lastExtend) >= stallRefreshInterval(b.stall) {
			_ = b.rc.SetReadDeadline(now.Add(b.stall))
			b.lastExtend = now
		}
	}
	return b.ReadCloser.Read(p)
}

// stallWriter wraps a download response with a rolling write deadline: it
// extends the write deadline by the stall window on first write and then at
// most once per min(250 ms, stall/4). A receiver that drains at any speed is
// never cut; one that stops reading is cut after the stall window.
type stallWriter struct {
	w          http.ResponseWriter
	rc         *http.ResponseController
	stall      time.Duration // <= 0 disables
	lastExtend time.Time
}

func (d *stallWriter) Write(p []byte) (int, error) {
	if d.stall > 0 {
		now := time.Now()
		if d.lastExtend.IsZero() || now.Sub(d.lastExtend) >= stallRefreshInterval(d.stall) {
			_ = d.rc.SetWriteDeadline(now.Add(d.stall))
			d.lastExtend = now
		}
	}
	return d.w.Write(p)
}

// ---- incoming uploads ----

// maxMetadataBytes bounds the JSON upload-metadata request body. The body
// holds a filename and a byte count; the sanitizer clamps names far below
// this, so 4 KiB is a hugely generous bound and anything larger is plainly
// not metadata.
const maxMetadataBytes = 4 * 1024

const maxBatchMetadataBytes = 1024 * 1024

// uploadJSON is the phone-visible view of an upload record. It deliberately
// omits the session key and the server-side absolute paths: the phone needs
// the record's identity and progress, not disk layout.
type uploadJSON struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	// Uploaded is the live byte counter; it stays zero until the content
	// stream starts.
	Uploaded int64 `json:"uploaded"`
}

func toUploadJSON(u transfer.Upload) uploadJSON {
	return uploadJSON{
		ID:       u.ID,
		Name:     u.Name,
		Size:     u.Size,
		Created:  u.Created,
		State:    string(u.State),
		Reason:   u.Reason,
		Uploaded: u.Uploaded,
	}
}

func isQRSharingPaused(svcs *Services, sess *session.Session) bool {
	if svcs == nil || svcs.Visibility == nil || sess == nil {
		return false
	}
	if !svcs.Visibility.Evaluate().QRSharingPaused {
		return false
	}
	return sess.Kind() != session.KindDevice
}

// handleUploadDeclare serves POST /api/uploads: phase one of the two-phase
// receive protocol. The phone submits metadata (filename, size) and gets a
// pending record; only after the desktop user approves may it stream the
// body. The metadata body is bounded and parsed strictly (known fields
// only); anything larger or malformed is rejected before touching the
// approval machine.
func handleUploadDeclare(svcs *Services, _ time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			// requireSession guarantees this never happens; defensive.
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if isQRSharingPaused(svcs, sess) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMetadataBytes))
		if err != nil {
			if isMaxBytes(err) || errors.Is(err, io.ErrUnexpectedEOF) {
				writeError(w, http.StatusRequestEntityTooLarge,
					"metadata body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "reading metadata body")
			return
		}
		if len(body) > maxMetadataBytes {
			// A MaxBytesReader only errors once the excess write happens;
			// for readers that stop exactly at the line the length check
			// is the backstop.
			writeError(w, http.StatusRequestEntityTooLarge, "metadata body too large")
			return
		}

		var meta struct {
			Name           string `json:"name"`
			Size           int64  `json:"size"`
			LastModifiedMs int64  `json:"lastModifiedMs,omitempty"`
			SHA256         string `json:"sha256,omitempty"`
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&meta); err != nil {
			writeError(w, http.StatusBadRequest, "invalid upload metadata JSON")
			return
		}
		if err := transfer.ValidateModTimeMs(meta.LastModifiedMs); err != nil {
			writeError(w, http.StatusBadRequest, "invalid lastModifiedMs")
			return
		}

		authDeviceID := r.Header.Get("X-Flitnix-Device-ID")
		authNonce := r.Header.Get("X-Flitnix-Nonce")
		authTimestamp := r.Header.Get("X-Flitnix-Timestamp")
		authSig := r.Header.Get("X-Flitnix-Signature")

		autoApproveUpload := false
		approvalReason := "untrusted session requires manual approval"
		if authDeviceID != "" {
			if svcs.Devices == nil || svcs.HostIdentity == nil {
				writeError(w, http.StatusUnauthorized, "trusted devices not enabled")
				return
			}
			dev, exists := svcs.Devices.Get(authDeviceID)
			if !exists {
				writeError(w, http.StatusUnauthorized, "device not enrolled")
				return
			}
			ts, tsErr := strconv.ParseInt(authTimestamp, 10, 64)
			if tsErr != nil {
				writeError(w, http.StatusUnauthorized, "invalid timestamp")
				return
			}
			now := time.Now().UTC()
			claimedTime := time.Unix(ts, 0).UTC()
			diff := now.Sub(claimedTime)
			if diff < 0 {
				diff = -diff
			}
			if diff > 60*time.Second {
				writeError(w, http.StatusUnauthorized, "challenge expired or clock skew")
				return
			}

			if meta.SHA256 == "" {
				writeError(w, http.StatusBadRequest, "unbound upload: missing sha256 digest")
				return
			}

			cManifest := &transfer.CanonicalManifest{
				Kind: string(transfer.BatchKindFiles),
				Items: []transfer.CanonicalManifestItem{
					{
						DisplayName: meta.Name,
						Sequence:    1,
						SHA256:      meta.SHA256,
						Size:        strconv.FormatInt(meta.Size, 10),
					},
				},
			}
			_, manifestHashHex, cErr := transfer.ComputeManifestSHA256(cManifest)
			if cErr != nil {
				writeError(w, http.StatusBadRequest, "failed to compute manifest digest: "+cErr.Error())
				return
			}

			authPayload := devices.BuildAuthV2Payload(svcs.HostIdentity.HostID, authDeviceID, ts, authNonce, manifestHashHex)
			validSig, sigErr := svcs.Devices.VerifySignature(authDeviceID, authPayload, authSig)
			if sigErr != nil || !validSig {
				writeError(w, http.StatusUnauthorized, "invalid manifest signature")
				return
			}

			if err := svcs.Devices.ValidateAndConsumeTransferChallenge(svcs.HostIdentity.HostID, authDeviceID, authNonce, ts, 60*time.Second); err != nil {
				writeError(w, http.StatusUnauthorized, "challenge nonce invalid or replayed: "+err.Error())
				return
			}

			visMode := devices.VisibilityTrustedOnly
			if svcs.Visibility != nil {
				visMode = svcs.Visibility.Evaluate().Mode
			}
			decision := devices.EvaluateAutoApproval(&dev, visMode, []devices.ApprovalCandidate{
				{Name: meta.Name, Size: meta.Size},
			})
			autoApproveUpload = decision.AutoApproved
			approvalReason = decision.RequiresManualReason
		} else if sess.Kind() == session.KindDevice && svcs.Devices != nil {
			if dev, exists := svcs.Devices.Get(sess.DeviceID()); exists {
				visMode := devices.VisibilityTrustedOnly
				if svcs.Visibility != nil {
					visMode = svcs.Visibility.Evaluate().Mode
				}
				decision := devices.EvaluateAutoApproval(&dev, visMode, []devices.ApprovalCandidate{
					{Name: meta.Name, Size: meta.Size},
				})
				autoApproveUpload = decision.AutoApproved
				approvalReason = decision.RequiresManualReason
			}
		}

		up, err := svcs.Transfers.DeclareWithDigest(sess.Key(), meta.Name, meta.Size, meta.SHA256, authDeviceID)
		switch {
		case err == nil:
			if devName := sessionDeviceDisplayName(svcs, sess, authDeviceID); devName != "" {
				_ = svcs.Transfers.SetUploadDeviceName(up.ID, devName)
			}
			if meta.LastModifiedMs > 0 {
				if mErr := svcs.Transfers.SetUploadModTime(up.ID, meta.LastModifiedMs); mErr != nil {
					_ = svcs.Transfers.Cancel(up.ID)
					writeError(w, http.StatusBadRequest, "invalid lastModifiedMs")
					return
				}
				up.LastModifiedMs = meta.LastModifiedMs
			}
			if autoApproveUpload {
				if decidedUp, decErr := svcs.Transfers.Decide(up.ID, true); decErr == nil {
					up = decidedUp
				}
			} else if approvalReason != "" {
				_ = svcs.Transfers.SetApprovalReason(up.ID, approvalReason)
				up.ApprovalReason = approvalReason
			}
		case errors.Is(err, transfer.ErrInvalidUpload),
			errors.Is(err, transfer.ErrInvalidFilename):
			writeError(w, http.StatusBadRequest, "invalid filename or size")
			return
		case errors.Is(err, transfer.ErrNoCapacity):
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusServiceUnavailable,
				"too many pending uploads; wait for the desktop to decide on the existing ones")
			return
		case errors.Is(err, transfer.ErrInsufficientStorage):
			writeInsufficientStorage(w)
			return
		default:
			writeError(w, http.StatusInternalServerError, "upload declaration failed")
			return
		}

		evType := events.TypeUploadPending
		if autoApproveUpload {
			evType = events.TypeUploadUpdated
		}
		svcs.EmitPersonal(sess.Key(), evType, toUploadJSON(up))

		writeJSON(w, http.StatusCreated, toUploadJSON(up))
	}
}

// isMaxBytes detects *http.MaxBytesError (Go 1.19+).
func isMaxBytes(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

// maxControlBytes bounds the JSON body of a small, fixed-shape control
// request: the three pairing phases, the device auth challenge, the
// auto-approve flag and upload completion. Every such payload is a handful of
// short strings and booleans, so 8 KiB is generous by orders of magnitude and
// anything larger is not a control request.
//
// This deliberately does NOT bound upload or download bodies: streaming data
// is capped by the declared size and the tus offset rules instead, and a
// MaxBytesReader here would break the large-file path.
const maxControlBytes = 8 * 1024

// Field-strictness choices for decodeControlJSON, named so call sites stay
// readable. Both values preserve the strictness each handler had before the
// body bound was added; neither is a policy change.
const (
	rejectUnknownFields = true
	allowUnknownFields  = false
)

// decodeControlJSON reads one maxControlBytes-bounded JSON object from the
// request body into dst and reports whether the handler should continue.
//
// Oversized payloads answer 413 and are never buffered in full; malformed JSON
// answers invalidMsg as 400. The response is written before returning false,
// so callers only need to `return`.
func decodeControlJSON(w http.ResponseWriter, r *http.Request, dst any, invalidMsg string, disallowUnknown bool) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxControlBytes))
	if err != nil {
		if isMaxBytes(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, invalidMsg)
		return false
	}
	if len(body) > maxControlBytes {
		// MaxBytesReader only errors once the excess write happens; a reader
		// that stops exactly on the boundary is caught by this backstop.
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, invalidMsg)
		return false
	}
	return true
}

// handleUploadStatus serves GET /api/uploads/{id}: the phone polls its own
// upload record. Records of other sessions are indistinguishable from
// unknown ones (404), so a token holder can never probe another session's
// business or even learn that an ID exists.
func handleUploadStatus(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		u, ok := svcs.Transfers.Get(id)
		if !ok || u.Session != sess.Key() {
			writeError(w, http.StatusNotFound, "upload not found")
			return
		}
		writeJSON(w, http.StatusOK, toUploadJSON(u))
	}
}

// uploadResultJSON is the success body of PUT content. It reports the exact
// byte count and digest of what landed on disk; the absolute server path
// stays private to the desktop.
type uploadResultJSON struct {
	Written int64  `json:"written"`
	SHA256  string `json:"sha256"`
}

// handleUploadContent serves PUT /api/uploads/{id}/content: phase two of
// the receive protocol. The stream is bounded by the approved size and
// hashed while written; truncation, overrun, disk failures and desktop
// cancellation each end with an honest error. The session is pinned for the
// stream's duration so the idle timer can never abort an in-flight large
// transfer, and the rolling stall deadline detects senders that stop
// making progress.
func handleUploadContent(svcs *Services, stall time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		var devID string
		if upRec, ok := svcs.Transfers.Get(id); ok {
			devID = upRec.DeviceID
			if devID != "" && svcs.Devices != nil {
				if _, exists := svcs.Devices.Get(devID); !exists {
					writeError(w, http.StatusUnauthorized, "device revoked")
					return
				}
			}
		}
		sess.Begin()
		defer sess.End()
		if svcs.Inhibitor != nil {
			pLease, pErr := svcs.Inhibitor.Acquire("Receiving upload " + id)
			if pErr != nil {
				diagnose(svcs, "power inhibitor acquire failed: %v", pErr)
			} else if pLease != nil {
				defer pLease.Release()
			}
		}
		rawBody, effStall := effectiveUploadStream(svcs, r.Context(), r.Body, stall)
		body := &stallBodyReader{
			ReadCloser: rawBody,
			rc:         http.NewResponseController(w),
			stall:      effStall,
		}
		res, err := svcs.Transfers.SubmitContentWithPublish(id, sess.Key(), body, func(up transfer.Upload) {
			svcs.EmitPersonalProgress(sess.Key(), "up:"+id, events.TypeUploadProgress, toUploadJSON(up))
		}, func() error {
			if devID != "" && svcs.Devices != nil {
				if _, exists := svcs.Devices.Get(devID); !exists {
					return errors.New("device revoked mid-transfer")
				}
			}
			return nil
		})
		if upAfter, ok := svcs.Transfers.Get(id); ok {
			svcs.EmitPersonal(sess.Key(), events.TypeUploadUpdated, toUploadJSON(upAfter))
		}
		if err != nil {
			writeUploadStreamError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, uploadResultJSON{Written: res.Written, SHA256: res.SHA256})
	}
}

func handleBatchCreate(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if isQRSharingPaused(svcs, sess) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBatchMetadataBytes))
		if err != nil || len(body) > maxBatchMetadataBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "batch manifest too large")
			return
		}
		var manifest transfer.BatchManifest
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&manifest); err != nil {
			writeError(w, http.StatusBadRequest, "invalid batch manifest JSON")
			return
		}
		if manifest.Kind == transfer.BatchKindFiles {
			for i := range manifest.Items {
				if manifest.Items[i].DisplayName == "" {
					name, nameErr := transfer.SanitizeRelativePath(manifest.Items[i].RelativePath)
					if nameErr != nil || strings.Contains(name, "/") {
						writeError(w, http.StatusBadRequest, "invalid batch filename")
						return
					}
					manifest.Items[i].DisplayName = name
				}
				manifest.Items[i].RelativePath = ""
			}
		}
		validated, err := transfer.ValidateManifest(manifest)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		manifest = validated.BatchManifest
		activePolicy := svcs.Transfers.ConflictPolicy()
		// Host policy is authoritative; clients cannot silently escalate to overwrite.
		manifest.ConflictPolicy = string(activePolicy)

		authDeviceID := r.Header.Get("X-Flitnix-Device-ID")
		authNonce := r.Header.Get("X-Flitnix-Nonce")
		authTimestamp := r.Header.Get("X-Flitnix-Timestamp")
		authSig := r.Header.Get("X-Flitnix-Signature")

		autoApproveBatch := false
		batchApprovalReason := "untrusted session requires manual approval"
		if authDeviceID != "" {
			if svcs.Devices == nil || svcs.HostIdentity == nil {
				writeError(w, http.StatusUnauthorized, "trusted devices not enabled")
				return
			}
			dev, exists := svcs.Devices.Get(authDeviceID)
			if !exists {
				writeError(w, http.StatusUnauthorized, "device not enrolled")
				return
			}
			ts, tsErr := strconv.ParseInt(authTimestamp, 10, 64)
			if tsErr != nil {
				writeError(w, http.StatusUnauthorized, "invalid timestamp")
				return
			}
			now := time.Now().UTC()
			claimedTime := time.Unix(ts, 0).UTC()
			diff := now.Sub(claimedTime)
			if diff < 0 {
				diff = -diff
			}
			if diff > 60*time.Second {
				writeError(w, http.StatusUnauthorized, "challenge expired or clock skew")
				return
			}

			// Gate 6: Manifest Binds RFC 8785 SHA-256 Digests
			for _, item := range manifest.Items {
				if item.SHA256 == "" {
					writeError(w, http.StatusBadRequest, "unbound manifest: missing sha256 digests")
					return
				}
			}
			cManifest, cErr := transfer.CanonicalManifestFromBatch(manifest, nil)
			if cErr != nil {
				writeError(w, http.StatusBadRequest, "failed to canonicalize manifest: "+cErr.Error())
				return
			}
			_, manifestHashHex, cErr := transfer.ComputeManifestSHA256(cManifest)
			if cErr != nil {
				writeError(w, http.StatusBadRequest, "failed to compute manifest digest: "+cErr.Error())
				return
			}

			// Gate 5: Ed25519 Signature Matches dev.PublicKey
			authPayload := devices.BuildAuthV2Payload(svcs.HostIdentity.HostID, authDeviceID, ts, authNonce, manifestHashHex)
			validSig, sigErr := svcs.Devices.VerifySignature(authDeviceID, authPayload, authSig)
			if sigErr != nil || !validSig {
				writeError(w, http.StatusUnauthorized, "invalid manifest signature")
				return
			}

			// Gate 7: Single-Use Nonce Invalidation
			if err := svcs.Devices.ValidateAndConsumeTransferChallenge(svcs.HostIdentity.HostID, authDeviceID, authNonce, ts, 60*time.Second); err != nil {
				writeError(w, http.StatusUnauthorized, "challenge nonce invalid or replayed: "+err.Error())
				return
			}

			visMode := devices.VisibilityTrustedOnly
			if svcs.Visibility != nil {
				visMode = svcs.Visibility.Evaluate().Mode
			}
			candidates := make([]devices.ApprovalCandidate, 0, len(manifest.Items))
			for _, item := range manifest.Items {
				name := item.DisplayName
				if item.RelativePath != "" {
					name = item.RelativePath
				}
				candidates = append(candidates, devices.ApprovalCandidate{Name: name, Size: item.Size})
			}
			decision := devices.EvaluateAutoApproval(&dev, visMode, candidates)
			autoApproveBatch = decision.AutoApproved
			batchApprovalReason = decision.RequiresManualReason
		} else if sess.Kind() == session.KindDevice && svcs.Devices != nil {
			if dev, exists := svcs.Devices.Get(sess.DeviceID()); exists {
				visMode := devices.VisibilityTrustedOnly
				if svcs.Visibility != nil {
					visMode = svcs.Visibility.Evaluate().Mode
				}
				candidates := make([]devices.ApprovalCandidate, 0, len(manifest.Items))
				for _, item := range manifest.Items {
					name := item.DisplayName
					if item.RelativePath != "" {
						name = item.RelativePath
					}
					candidates = append(candidates, devices.ApprovalCandidate{Name: name, Size: item.Size})
				}
				decision := devices.EvaluateAutoApproval(&dev, visMode, candidates)
				autoApproveBatch = decision.AutoApproved
				batchApprovalReason = decision.RequiresManualReason
			}
		}

		var quotaTempID string
		if quota := svcs.Transfers.Quota(); quota != nil {
			dir := svcs.Transfers.Store().Dir()
			if autoApproveBatch {
				tempID, qidErr := transfer.NewOpaqueID()
				if qidErr != nil {
					writeBatchError(w, qidErr)
					return
				}
				quotaTempID = "batch-pending:" + tempID
				if qerr := quota.Reserve(quotaTempID, sess.Key(), dir, validated.TotalBytes); qerr != nil {
					writeBatchError(w, qerr)
					return
				}
			} else {
				if _, qerr := quota.CheckAvailable(dir, validated.TotalBytes); qerr != nil {
					writeBatchError(w, qerr)
					return
				}
			}
		}

		orgRule := svcs.Transfers.OrganizationRule()
		devName := sessionDeviceDisplayName(svcs, sess, authDeviceID)
		syncFolderID := strings.TrimSpace(r.Header.Get("X-Flitnix-Sync-Folder-ID"))
		var syncFolder *flitsync.WatchFolder
		if syncFolderID != "" {
			if svcs.Sync == nil || sess.Kind() != session.KindDevice || sess.DeviceID() == "" {
				writeErrorCode(w, http.StatusForbidden, "sync batch requires an authenticated trusted device session", "untrusted_sync_peer")
				return
			}
			wf, wfErr := svcs.Sync.ResolveAuthorizedFolderForPeer(syncFolderID, sess.DeviceID())
			if wfErr != nil {
				writeErrorCode(w, http.StatusForbidden, wfErr.Error(), "untrusted_sync_peer")
				return
			}
			if manifest.Kind != transfer.BatchKindFolder {
				writeError(w, http.StatusBadRequest, "sync batches must use folder kind")
				return
			}
			syncFolder = &wf
			// Sync batches honor the watch folder's configured policy when explicit overwrite/skip is set.
			if wf.ConflictPolicy != "" {
				manifest.ConflictPolicy = wf.ConflictPolicy
			}
		}

		var resolvedRoot string
		if manifest.Kind == transfer.BatchKindFolder && syncFolder == nil {
			var folderSubdir string
			if orgRule == transfer.OrgByDevice || orgRule == transfer.OrgByDate {
				folderSubdir = transfer.OrganizationSubdir(orgRule, manifest.RootName, devName, 0, svcs.now())
			}
			resolvedRoot, err = svcs.Transfers.Store().AllocateFolderRootOrganized(folderSubdir, manifest.RootName)
			if err != nil {
				if quotaTempID != "" {
					svcs.Transfers.Quota().Release(quotaTempID)
				}
				writeBatchError(w, err)
				return
			}
		}
		view, err := svcs.Coordinator.CreateBatch(sess.Key(), manifest)
		if err != nil {
			if quotaTempID != "" {
				svcs.Transfers.Quota().Release(quotaTempID)
			}
			// Undo the on-disk root reservation: the batch will never
			// exist, so the empty directory must not linger on the
			// desktop's receive disk.
			if resolvedRoot != "" {
				_ = svcs.Transfers.Store().DiscardFolderRoot(resolvedRoot)
			}
			writeBatchError(w, err)
			return
		}
		// Every item gets a batch-linked upload record. They are owned by the
		// batch decision, so they never show up as standalone approval
		// requests. A failure part-way must leave nothing behind: cancel the
		// records already declared as well as the batch itself.
		declared := make([]string, 0, len(view.Items))
		quotaItems := make([]transfer.QuotaBatchItem, 0, len(view.Items))
		abort := func(cause error) {
			if quotaTempID != "" {
				svcs.Transfers.Quota().Release(quotaTempID)
			}
			// A failed reserve loop cannot have streamed content in the
			// pre-approval window (content needs an approved item), so
			// the discard sees an empty directory; nothing is removed
			// if anything ever grew inside it.
			if resolvedRoot != "" {
				if resolvedRoot != "" {
					_ = svcs.Transfers.Store().DiscardFolderRoot(resolvedRoot)
				}
			}
			for _, id := range declared {
				_ = svcs.Transfers.Cancel(id)
			}
			_, _ = svcs.Coordinator.CancelBatch(sess.Key(), view.ID)
			writeBatchError(w, cause)
		}
		for _, item := range view.Items {
			var root, relative string
			if manifest.Kind == transfer.BatchKindFolder {
				root, relative = resolvedRoot, item.RelativePath
			}
			up, declareErr := svcs.Transfers.DeclareBatchItemPreReserved(sess.Key(), root, relative, item.DisplayName, item.DeclaredSize, item.SHA256, authDeviceID)
			if declareErr != nil {
				abort(declareErr)
				return
			}
			if syncFolder != nil {
				if tErr := svcs.Transfers.SetUploadTargetDir(up.ID, syncFolder.ID, syncFolder.LocalPath); tErr != nil {
					abort(tErr)
					return
				}
				// The watch folder's conflict policy must reach the commit path,
				// otherwise updates are published as "name (1)" duplicates.
				if manifest.ConflictPolicy != "" {
					if pErr := svcs.Transfers.SetUploadConflictPolicy(up.ID, transfer.NormalizeConflictPolicy(manifest.ConflictPolicy)); pErr != nil {
						abort(pErr)
						return
					}
				}
			}
			if devName != "" {
				_ = svcs.Transfers.SetUploadDeviceName(up.ID, devName)
			}
			if !autoApproveBatch && batchApprovalReason != "" {
				_ = svcs.Transfers.SetApprovalReason(up.ID, batchApprovalReason)
			}
			if item.LastModifiedMs > 0 {
				if mErr := svcs.Transfers.SetUploadModTime(up.ID, item.LastModifiedMs); mErr != nil {
					abort(fmt.Errorf("%w: invalid lastModifiedMs: %v", transfer.ErrInvalidBatch, mErr))
					return
				}
			}
			declared = append(declared, up.ID)
			quotaItems = append(quotaItems, transfer.QuotaBatchItem{ID: up.ID, Bytes: item.DeclaredSize})
			svcs.Transfers.SetBatchContext(up.ID, view.ID, item.ID)
			if mapErr := svcs.Coordinator.SetItemContentID(sess.Key(), view.ID, item.ID, up.ID); mapErr != nil {
				abort(mapErr)
				return
			}
		}
		if quotaTempID != "" {
			svcs.Transfers.Quota().Replace(quotaTempID, sess.Key(), svcs.Transfers.Store().Dir(), quotaItems)
			quotaTempID = ""
		}

		// Preflight duplicate detection (G18): only executed when skip_identical or ask is enabled,
		// so default keep_both transfers incur zero extra disk stat or hashing overhead.
		if syncFolder == nil && (activePolicy == transfer.ConflictSkipIdentical || activePolicy == transfer.ConflictAsk) {
			store := svcs.Transfers.Store()
			dupCoordIDs := make(map[string]bool)
			var skipCoordIDs []string
			var skipContentIDs []string
			skipPaths := make(map[string]string)
			for i, item := range view.Items {
				if item.SHA256 == "" {
					continue
				}
				var root, rel, orgSubdir string
				if manifest.Kind == transfer.BatchKindFolder {
					root, rel = manifest.RootName, item.RelativePath
					if orgRule == transfer.OrgByDevice || orgRule == transfer.OrgByDate {
						orgSubdir = transfer.OrganizationSubdir(orgRule, manifest.RootName, devName, item.LastModifiedMs, svcs.now())
					}
				} else if orgRule != transfer.OrgFlat {
					orgSubdir = transfer.OrganizationSubdir(orgRule, item.DisplayName, devName, item.LastModifiedMs, svcs.now())
				}
				dres, derr := store.CheckDuplicateInSubdir(orgSubdir, root, rel, item.DisplayName, item.SHA256, item.DeclaredSize)
				if derr == nil && dres.Identical && !dres.UnsafeTarget {
					dupCoordIDs[item.ID] = true
					if activePolicy == transfer.ConflictSkipIdentical {
						skipCoordIDs = append(skipCoordIDs, item.ID)
						if i < len(declared) {
							cid := declared[i]
							skipContentIDs = append(skipContentIDs, cid)
							skipPaths[cid] = dres.ExistingPath
						}
					}
				}
			}
			if len(dupCoordIDs) > 0 {
				if marked, mErr := svcs.Coordinator.MarkDuplicateItems(sess.Key(), view.ID, dupCoordIDs); mErr == nil {
					view = marked
				}
			}
			if activePolicy == transfer.ConflictSkipIdentical && len(skipCoordIDs) > 0 {
				_ = svcs.Transfers.SkipBatchItems(skipContentIDs, skipPaths)
				if skippedView, sErr := svcs.Coordinator.SkipDuplicateItems(sess.Key(), view.ID, skipCoordIDs); sErr == nil {
					view = skippedView
				}
				// Filter remaining non-skipped items for auto-approval
				skipSet := make(map[string]bool, len(skipContentIDs))
				for _, cid := range skipContentIDs {
					skipSet[cid] = true
				}
				remDeclared := declared[:0]
				for _, cid := range declared {
					if !skipSet[cid] {
						remDeclared = append(remDeclared, cid)
					}
				}
				declared = remDeclared
			}
		}

		if autoApproveBatch && len(declared) > 0 {
			if decErr := svcs.Transfers.DecideBatchItems(declared, true); decErr != nil {
				abort(decErr)
				return
			}
			approvedView, appErr := svcs.Coordinator.ApproveBatch(sess.Key(), view.ID)
			if appErr == nil {
				view = approvedView
			}
		}
		if svcs.OnBatchPending != nil {
			svcs.OnBatchPending(sess.Key(), view, r.RemoteAddr)
		}
		batchEvType := events.TypeBatchPending
		if autoApproveBatch {
			batchEvType = events.TypeBatchUpdated
		}
		svcs.EmitPersonal(sess.Key(), batchEvType, view)
		writeJSON(w, http.StatusCreated, view)
	}
}

func handleBatchStatus(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		view, err := svcs.Coordinator.GetBatch(sess.Key(), r.PathValue("id"))
		if err != nil {
			writeBatchError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	}
}

// handleBatchItemCancel serves DELETE /api/batches/{id}/items/{itemID}: the
// phone withdraws one item it declared, without canceling the rest of the
// batch. The authenticated session is the only authority: another session's
// (or an unknown) batch/item is answered 404, exactly like a missing one.
// An item whose state cannot be canceled answers 409. Repeating a cancel for
// an already canceled item succeeds, so a retry after a lost response is safe.
//
// The success body is the authoritative batch snapshot, so the phone never has
// to guess whether the item or the batch moved. The matching upload record is
// withdrawn after the coordinator lock is released: a queued record has no
// part file, and an active stream's sink is aborted by the cancellation
// callback, leaving no pin, record or temporary file behind.
//
// A withdrawal can arrive while the item's bytes are being published. The
// upload record is the only place where those two decisions are ordered, so
// the request asks it first (ReserveCancel) and only cancels the coordinator
// item if the cancel actually won. An item that was already published keeps
// its completed state, its completed record and its file, and the phone is
// answered 409 so it refreshes into that authoritative snapshot instead of
// showing a cancellation that the receive folder contradicts.
func handleBatchItemCancel(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID, itemID := r.PathValue("id"), r.PathValue("itemID")
		var contentID string
		if id, idErr := svcs.Coordinator.ItemContentID(sess.Key(), batchID, itemID); idErr == nil {
			contentID = id
		}
		if contentID != "" {
			authority, err := svcs.Transfers.ReserveCancel(contentID)
			switch {
			case errors.Is(err, transfer.ErrUploadNotFound):
				// The record was already pruned, so nothing of its own is
				// publishing: the batch item is the only authority left.
			case authority != transfer.CancelWins:
				// Publication (or the end of the upload) already decided this
				// item. Leave every layer describing that outcome: rewriting
				// the coordinator item now would contradict the file.
				writeError(w, http.StatusConflict, cancelRefusal(authority, err))
				return
			case err != nil:
				writeBatchError(w, err)
				return
			}
		}
		if err := svcs.Coordinator.CancelItem(sess.Key(), batchID, itemID); err != nil {
			writeBatchError(w, err)
			return
		}
		if contentID != "" {
			_ = svcs.Transfers.Cancel(contentID)
		}
		view, err := svcs.Coordinator.GetBatch(sess.Key(), batchID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

// cancelRefusal words the 409 that a withdrawal arriving after its item's
// bytes were already published (or after the upload ended another way) gets.
// Both cases use the existing error body shape, so the phone's existing
// "refresh and show the authoritative snapshot" path handles them unchanged.
func cancelRefusal(authority transfer.CancelAuthority, err error) string {
	if authority == transfer.CancelLostToPublication {
		return "the file was already received; it cannot be canceled"
	}
	if err != nil {
		return "the upload has already ended"
	}
	return "batch item is not eligible"
}

func handleBatchContent(svcs *Services, stall time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID, itemID := r.PathValue("batchID"), r.PathValue("itemID")
		sess.Begin()
		defer sess.End()
		// Claim the named item. Parallel workers opt into bounded concurrent claiming
		// via X-Flitnix-Stream: parallel; standard requests preserve strict FIFO
		// next-item verification.
		var lease transfer.TransferLease
		var err error
		if r.Header.Get("X-Flitnix-Stream") == "parallel" {
			lease, err = svcs.Coordinator.ClaimItemConcurrent(sess.Key(), batchID, itemID)
		} else {
			lease, err = svcs.Coordinator.ClaimItem(sess.Key(), batchID, itemID)
		}
		if err != nil {
			writeBatchError(w, err)
			return
		}
		diagnose(svcs, "batch item claim session=%s batch=%s item=%s bytes=%d",
			shortKey(sess.Key()), shortID(batchID), shortID(itemID), lease.DeclaredSize)
		contentID, err := svcs.Coordinator.ItemContentID(sess.Key(), batchID, itemID)
		if err != nil {
			failBatch(svcs, sess.Key(), lease, err)
			writeBatchError(w, err)
			return
		}
		var devID string
		if upRec, ok := svcs.Transfers.Get(contentID); ok {
			devID = upRec.DeviceID
			if devID != "" && svcs.Devices != nil {
				if _, exists := svcs.Devices.Get(devID); !exists {
					writeError(w, http.StatusUnauthorized, "device revoked")
					return
				}
			}
		}
		if err := svcs.Coordinator.RegisterCancellation(sess.Key(), lease, func() { _ = svcs.Transfers.Cancel(contentID) }); err != nil {
			// A cancel won the race between the claim and this registration.
			// The cancel is authoritative: withdraw the record instead of
			// publishing bytes for an item the phone already withdrew.
			_ = svcs.Transfers.Cancel(contentID)
			writeBatchError(w, err)
			return
		}
		if svcs.Inhibitor != nil {
			pLease, pErr := svcs.Inhibitor.Acquire(fmt.Sprintf("Receiving item %s in batch %s", itemID, batchID))
			if pErr != nil {
				diagnose(svcs, "power inhibitor acquire failed: %v", pErr)
			} else if pLease != nil {
				defer pLease.Release()
			}
		}
		rawBody, effStall := effectiveUploadStream(svcs, r.Context(), r.Body, stall)
		body := &stallBodyReader{ReadCloser: rawBody, rc: http.NewResponseController(w), stall: effStall}
		start := time.Now()
		// Quarter marks of large streams are the only mid-stream
		// diagnostics lines; small streams are described by their
		// claim/done lines alone. Both counters live in this handler's
		// closure, so nothing about the protocol changes.
		milestoneBytes := int64(0)
		if svcs.Diagnose != nil && lease.DeclaredSize >= diagMilestoneMinBytes {
			milestoneBytes = lease.DeclaredSize / 4
		}
		lastMilestone := int64(0)
		res, streamErr := svcs.Transfers.SubmitContentWithPublish(contentID, sess.Key(), body, func(up transfer.Upload) {
			_ = svcs.Coordinator.UpdateItemProgress(sess.Key(), lease, up.Uploaded)
			svcs.EmitPersonalProgress(sess.Key(), "batch:"+batchID+":"+itemID, events.TypeBatchProgress, map[string]any{
				"batchId":      batchID,
				"itemId":       itemID,
				"transferred":  up.Uploaded,
				"declaredSize": lease.DeclaredSize,
				"speed":        up.Speed,
			})
			for lastMilestone < 3 && milestoneBytes > 0 && up.Uploaded >= (lastMilestone+1)*milestoneBytes {
				lastMilestone++
				diagnose(svcs, "batch item progress session=%s item=%s at=%d%%",
					shortKey(sess.Key()), shortID(itemID), lastMilestone*25)
			}
		}, func() error {
			if devID != "" && svcs.Devices != nil {
				if _, exists := svcs.Devices.Get(devID); !exists {
					return errors.New("device revoked mid-transfer")
				}
			}
			return svcs.Coordinator.MarkItemPublishing(sess.Key(), lease)
		})
		if errors.Is(streamErr, transfer.ErrCanceled) {
			// The upload record was withdrawn while this stream owned it, so
			// the cancellation is the intended outcome rather than a fault:
			// keep the item canceled instead of failing the whole batch. If
			// the withdrawal already reached the coordinator this is the
			// idempotent no-op; if this path gets there first, it performs the
			// cancellation the request asked for (and that later request then
			// finds the item already canceled).
			_ = svcs.Coordinator.CancelItem(sess.Key(), batchID, itemID)
			if v, vErr := svcs.Coordinator.GetBatch(sess.Key(), batchID); vErr == nil {
				svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, v)
			}
			diagnose(svcs, "batch item canceled session=%s item=%s bytes=%d elapsed=%s",
				shortKey(sess.Key()), shortID(itemID), res.Written, time.Since(start))
			writeUploadStreamError(w, streamErr)
			return
		}
		if streamErr != nil {
			failBatch(svcs, sess.Key(), lease, streamErr)
			if v, vErr := svcs.Coordinator.GetBatch(sess.Key(), batchID); vErr == nil {
				svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, v)
			}
			diagnose(svcs, "batch item failed session=%s item=%s bytes=%d reason=%s elapsed=%s",
				shortKey(sess.Key()), shortID(itemID), res.Written,
				classifyStreamFailure(r, streamErr), time.Since(start))
			writeUploadStreamError(w, streamErr)
			return
		}
		diagnose(svcs, "batch item done session=%s item=%s bytes=%d elapsed=%s",
			shortKey(sess.Key()), shortID(itemID), res.Written, time.Since(start))
		compact := r.Header.Get("X-Flitnix-Compact-Ack") == "1"
		recordSyncCommit(svcs, contentID, res.SHA256)
		view, completeErr := svcs.Coordinator.CompleteItemWithResolution(sess.Key(), lease, res.SHA256, res.Resolution, compact)
		if completeErr != nil {
			writeBatchError(w, completeErr)
			return
		}
		isTerminal := view.State == transfer.BatchStateCompleted ||
			view.State == transfer.BatchStateFailed ||
			view.State == transfer.BatchStateCanceled
		if !compact || isTerminal {
			if fullView, vErr := svcs.Coordinator.GetBatch(sess.Key(), batchID); vErr == nil {
				svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, fullView)
			} else {
				svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
			}
		} else {
			svcs.EmitPersonalProgress(sess.Key(), "batch-state:"+batchID, events.TypeBatchUpdated, view)
		}
		writeJSON(w, http.StatusOK, struct {
			Written    int64              `json:"written"`
			SHA256     string             `json:"sha256"`
			Resolution string             `json:"resolution,omitempty"`
			Batch      transfer.BatchView `json:"batch"`
		}{res.Written, res.SHA256, res.Resolution, view})
	}
}

// failBatch ends a batch whose content stream failed or was interrupted. The
// item that failed keeps its error, the unstarted items are canceled in both
// the coordinator and the upload service (so no approved record lingers), and
// the session queue stays usable for a fresh batch. If the desktop already
// canceled the batch the lease is gone and nothing further is changed.
func failBatch(svcs *Services, sessionKey string, lease transfer.TransferLease, cause error) {
	view, err := svcs.Coordinator.FailBatch(sessionKey, lease, cause)
	if err != nil {
		return
	}
	for _, item := range view.Items {
		if item.State != transfer.ItemStateCanceled {
			continue
		}
		if contentID, idErr := svcs.Coordinator.ItemContentID(sessionKey, view.ID, item.ID); idErr == nil {
			_ = svcs.Transfers.Cancel(contentID)
		}
	}
}

func writeInsufficientStorage(w http.ResponseWriter) {
	writeJSON(w, http.StatusInsufficientStorage, map[string]string{
		"code":  "insufficient_storage",
		"error": "Desktop storage is low. Free up disk space before sending these files.",
	})
}

func writeBatchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, transfer.ErrBatchNotFound), errors.Is(err, transfer.ErrItemNotFound),
		errors.Is(err, transfer.ErrWrongSession):
		writeError(w, http.StatusNotFound, "batch not found")
	case errors.Is(err, transfer.ErrQueuePaused):
		writeErrorCode(w, http.StatusConflict, "transfer queue is paused", "paused")
	case errors.Is(err, transfer.ErrNoEligibleItem):
		// Losing a concurrency claim is temporary; the mobile client retries
		// from the saved offset instead of marking the file as failed.
		writeErrorCode(w, http.StatusConflict, "no batch item is available yet", "queue_busy")
	case errors.Is(err, transfer.ErrInvalidTransition), errors.Is(err, transfer.ErrLeaseInvalid):
		writeError(w, http.StatusConflict, "batch item is not eligible")
	case errors.Is(err, transfer.ErrInvalidBatch), errors.Is(err, transfer.ErrInvalidFilename),
		errors.Is(err, transfer.ErrInvalidRelativePath):
		writeError(w, http.StatusBadRequest, "invalid batch manifest")
	case errors.Is(err, transfer.ErrInsufficientStorage):
		writeInsufficientStorage(w)
	case errors.Is(err, transfer.ErrNoCapacity):
		writeError(w, http.StatusServiceUnavailable, "transfer capacity unavailable")
	default:
		writeError(w, http.StatusInternalServerError, "batch operation failed")
	}
}

// writeUploadStreamError maps a failed content submission to an honest HTTP
// error. Once streaming begins the response has not been committed yet, so
// precise codes stay possible: sender-caused stream faults are the client's
// fault (400), state-machine refusals are conflicts (409 or 404), capacity
// caps are the server's load condition (503), disk exhaustion is 507, and
// other disk trouble is ours (500).
func writeUploadStreamError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, transfer.ErrUploadNotFound), errors.Is(err, transfer.ErrWrongSession):
		writeError(w, http.StatusNotFound, "upload not found")
	case errors.Is(err, transfer.ErrNotApproved):
		writeError(w, http.StatusConflict, "upload awaits desktop approval")
	case errors.Is(err, transfer.ErrAlreadyDecided),
		errors.Is(err, transfer.ErrUploadUnderway):
		writeError(w, http.StatusConflict, "upload is no longer in the content-accepting state")
	case errors.Is(err, transfer.ErrCanceled):
		writeError(w, http.StatusConflict, "upload was canceled by the desktop")
	case errors.Is(err, transfer.ErrInsufficientStorage):
		writeInsufficientStorage(w)
	case errors.Is(err, transfer.ErrNoCapacity):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "too many concurrent uploads")
	case errors.Is(err, transfer.ErrSizeExceeded):
		writeError(w, http.StatusBadRequest, "body exceeds the approved size")
	case errors.Is(err, transfer.ErrTruncated):
		writeError(w, http.StatusBadRequest, "body ended before the approved size")
	case errors.Is(err, transfer.ErrDigestMismatch):
		writeError(w, http.StatusBadRequest, "digest mismatch: content does not match expected sha256")
	default:
		writeError(w, http.StatusInternalServerError, "receiving the upload failed")
	}
}

// ---- desktop-shared files ----

// fileJSON is the phone-visible view of a shared file. The disk path stays
// private; the ID is opaque and keys the download endpoint.
type fileJSON struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Size             int64  `json:"size"`
	Category         string `json:"category,omitempty"`
	ThumbSupported   bool   `json:"thumbSupported,omitempty"`
	PreviewSupported bool   `json:"previewSupported,omitempty"`
}

func toFileJSON(sf transfer.SharedFile) fileJSON {
	info := preview.Classify(sf.Name, nil)
	return fileJSON{
		ID:               sf.ID,
		Name:             sf.Name,
		Size:             sf.Size,
		Category:         info.Category,
		ThumbSupported:   info.ThumbSupported,
		PreviewSupported: info.SafePreview,
	}
}

// serveFilesList serves GET /api/files: everything the desktop currently
// shares. Desktop-owned files are shared through explicit desktop actions
// and are visible to any authenticated phone in this stage.
func serveFilesList(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isQRSharingPaused(svcs, sessionFrom(r)) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		files := svcs.Registry.List()
		out := make([]fileJSON, len(files))
		for i, sf := range files {
			out[i] = toFileJSON(sf)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// downloadCopySize bounds each chunk the download loop moves between disk
// and network.
const downloadCopySize = 256 * 1024

// serveFileDownload serves GET /api/files/{id}/download: streams one file
// with Content-Length and a Content-Disposition carrying the sanitized
// filename. The size reported is the file's size at stream time (the
// registry's Add-time snapshot stays untouched); a file that vanished or
// stopped being a regular file answers 404. The session is pinned so the
// idle timer never aborts a long download.
func serveFileDownload(svcs *Services, grants *DownloadGrantStore, stall time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !isRequestPINUnlocked(r, sess) {
			writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
			return
		}
		if isQRSharingPaused(svcs, sess) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		sf, ok := svcs.Registry.Get(r.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, "shared file not found")
			return
		}

		f, info, err := openTrustedSource(sf.Path)
		if err != nil {
			writeError(w, http.StatusNotFound, "shared file no longer available")
			return
		}
		defer f.Close()

		size := info.Size()
		snap := captureFileSnapshot(f, sf.Path, info)

		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("ETag", snap.ETag)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", contentDisposition(sf.Name))

		useRange := shouldUseRangeServeContent(r, snap.ETag, info.ModTime())
		if r.Method == http.MethodHead {
			if useRange {
				seeker := &guardedRangeSeeker{f: f, snap: snap, ctx: r.Context(), sess: sess}
				http.ServeContent(w, r, sf.Name, info.ModTime(), seeker)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
			return
		}

		dlKey := "filedl:" + sf.ID + ":" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if !sess.TryReserveDownload(dlKey) {
			writeErrorCode(w, http.StatusGone, "download limit reached for this session", "download_limit_reached")
			return
		}
		dlCompleted := false
		defer func() {
			if dlCompleted {
				_, autoEnd := sess.ConsumeDownload(dlKey)
				if autoEnd {
					go endSessionForDownloadLimit(svcs, grants, sess)
				}
			} else {
				sess.ReleaseDownload(dlKey)
			}
		}()

		var downloadID string
		if svcs.Downloads != nil {
			dl, trackErr := svcs.Downloads.Start(sf.ID, sf.Name, sess.Key(), size)
			if trackErr != nil {
				writeError(w, http.StatusInternalServerError, "could not start download tracking")
				return
			}
			downloadID = dl.ID
			svcs.Downloads.Begin(downloadID)
		}
		if svcs.Inhibitor != nil {
			pLease, pErr := svcs.Inhibitor.Acquire("Downloading " + sf.Name)
			if pErr != nil {
				diagnose(svcs, "power inhibitor acquire failed: %v", pErr)
			} else if pLease != nil {
				defer pLease.Release()
			}
		}

		// Pin for the streaming duration, then stream.
		sess.Begin()
		defer sess.End()

		if useRange {
			seeker := &guardedRangeSeeker{
				f:          f,
				snap:       snap,
				ctx:        r.Context(),
				sess:       sess,
				downloads:  svcs.Downloads,
				downloadID: downloadID,
				bw:         svcs.Bandwidth,
			}
			http.ServeContent(w, r, sf.Name, info.ModTime(), seeker)
			seeker.flush()
			if seeker.err != nil {
				_ = forceClose(w, f)
				if svcs.Downloads != nil {
					svcs.Downloads.Fail(downloadID, publicDownloadError(seeker.err), seeker.read)
				}
				return
			}
			if svcs.Downloads != nil {
				svcs.Downloads.Finish(downloadID, seeker.read)
			}
			if seeker.rangeStart == 0 && seeker.read == size {
				dlCompleted = true
			}
			return
		}

		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		// For small files (<= 1 MiB) expose Content-Digest as a regular header
		// in one cached pass. Larger files stay single-pass without an illegal
		// Trailer header alongside Content-Length (RFC 9112 §6.3); the verified
		// SHA-256 is recorded in DownloadRegistry when the stream finishes.
		if size <= 1<<20 {
			pre := sha256.New()
			if _, err := io.Copy(pre, io.NewSectionReader(f, 0, size)); err == nil {
				preHex := hex.EncodeToString(pre.Sum(nil))
				if digestHdr := transfer.FormatContentDigest(preHex); digestHdr != "" {
					w.Header().Set("Content-Digest", digestHdr)
				}
				w.Header().Set("X-Content-SHA256", preHex)
			}
		}
		w.WriteHeader(http.StatusOK)

		out := &stallWriter{
			w:     w,
			rc:    http.NewResponseController(w),
			stall: effectiveDownloadStall(svcs, stall),
		}
		var bwCtrl *transfer.BandwidthController
		if svcs.Bandwidth != nil && svcs.Bandwidth.DownloadLimitBps() > 0 {
			bwCtrl = svcs.Bandwidth
		}

		bufPtr := transfer.GetCopyBuffer()
		defer transfer.PutCopyBuffer(bufPtr)
		var (
			bufs     [2][]byte
			bufIdx   int
			usePipe  = size >= transfer.AsyncHashMinBytes
			pipeHash *transfer.PipelinedSHA256
			streamHasher hash.Hash
		)
		bufs[0] = *bufPtr
		if usePipe {
			bufPtr1 := transfer.GetCopyBuffer()
			defer transfer.PutCopyBuffer(bufPtr1)
			bufs[1] = *bufPtr1
			pipeHash = transfer.NewPipelinedSHA256()
			defer pipeHash.Close()
		} else {
			streamHasher = sha256.New()
		}
		var written int64
		var sinceCheck int64
		var lastReported int64
		var lastProgressTime time.Time
		lastCheck := time.Now()
		for written < size {
			// A direct download is an authenticated transfer, so a session
			// that was revoked while the body was streaming must stop here
			// — the same policy the archive path applies through
			// guardedReader (errDownloadSession). Without this check a
			// revoked phone kept receiving every remaining byte and the
			// desktop recorded the transfer as `sent`, which made a dead
			// session look like a completed one. The response status line
			// is already committed, so the connection is cut instead of
			// sealed and the client sees a short body, not a whole file.
			if sess.Status() != session.StatusActive {
				_ = forceClose(w, f)
				if svcs.Downloads != nil {
					svcs.Downloads.Fail(downloadID, errDownloadSession.Error(), written)
				}
				return
			}
			if sinceCheck >= snapshotCheckBytes || time.Since(lastCheck) >= snapshotCheckEvery {
				sinceCheck = 0
				lastCheck = time.Now()
				if !fileMatchesSnapshot(f, snap) {
					_ = forceClose(w, f)
					if svcs.Downloads != nil {
						svcs.Downloads.Fail(downloadID, errSourceChanged.Error(), written)
					}
					return
				}
			}
			buf := bufs[bufIdx]
			n, rerr := f.Read(buf)
			if n > 0 {
				if usePipe {
					pipeHash.Submit(buf[:n])
					bufIdx ^= 1
				} else {
					streamHasher.Write(buf[:n])
				}
				wn, werr := out.Write(buf[:n])
				written += int64(wn)
				sinceCheck += int64(wn)
				if werr == nil && bwCtrl != nil {
					_ = bwCtrl.WaitDownload(r.Context(), wn)
				}
				now := time.Now()
				if svcs.Downloads != nil && (written-lastReported >= progressFlushBytes || now.Sub(lastProgressTime) >= progressFlushEvery || written == size) {
					svcs.Downloads.Progress(downloadID, written)
					lastReported = written
					lastProgressTime = now
				}
				if werr != nil || wn != n {
					// Body is committed; the client sees the cut stream.
					if svcs.Downloads != nil {
						svcs.Downloads.Fail(downloadID, "connection ended before the file was sent", written)
					}
					return
				}
			}
			if rerr != nil {
				if rerr == io.EOF && written == size {
					break
				}
				// Short file (shrank mid-stream) or a disk read error:
				// the headers already declared `size`, so abort the
				// connection rather than letting the client read a
				// complete-appearing but truncated body.
				_ = forceClose(w, f)
				if svcs.Downloads != nil {
					svcs.Downloads.Fail(downloadID, "file changed while it was being sent", written)
				}
				return
			}
		}

		// Always verify source snapshot at stream completion, even when the
		// final read filled the exact declared size without returning io.EOF.
		if !fileMatchesSnapshot(f, snap) {
			_ = forceClose(w, f)
			if svcs.Downloads != nil {
				svcs.Downloads.Fail(downloadID, errSourceChanged.Error(), written)
			}
			return
		}

		var actualSHA256 string
		if usePipe {
			actualSHA256 = hex.EncodeToString(pipeHash.Sum(nil))
		} else {
			actualSHA256 = hex.EncodeToString(streamHasher.Sum(nil))
		}
		if ferr := flushResponse(w); ferr != nil {
			_ = forceClose(w, f)
			if svcs.Downloads != nil {
				svcs.Downloads.Fail(downloadID, "connection ended before the file was sent", written)
			}
			return
		}

		if svcs.Downloads != nil {
			svcs.Downloads.FinishWithDigest(downloadID, written, actualSHA256)
		}
		if written == size {
			dlCompleted = true
		}
	}
}

// forceClose drops the underlying connection so a shorter-than-declared
// download is never mistaken for a complete one. Best effort.
func forceClose(w http.ResponseWriter, f *os.File) error {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return errors.New("server: cannot force-close: not a hijacker")
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return fmt.Errorf("server: cannot force-close: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// Discard any buffered body chunks; the response was already cut.
	_ = buf.Flush()
	return nil
}

// ---- page routes ----

// serveHome serves the embedded index page.
func serveHome(index []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireGetHead(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(index)
	}
}

// serveHealth reports server liveness as a small JSON document. It carries
// no request-derived data, so there is nothing to leak into logs or output.
func serveHealth(w http.ResponseWriter, r *http.Request) {
	if !requireGetHead(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func serveAssetBytes(contentType, cacheControl, swAllowed string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireGetHead(w, r) {
			return
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		if cacheControl != "" {
			w.Header().Set("Cache-Control", cacheControl)
		}
		if swAllowed != "" {
			w.Header().Set("Service-Worker-Allowed", swAllowed)
		}
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(body)
	}
}

const maxShareTargetFallbackBytes = 32 << 20 // 32 MiB cap for unauthenticated fallback POST

// handleShareTargetFallback handles /share-target when the Service Worker did
// not intercept the POST (e.g. non-SW test clients or unsupported contexts).
// It enforces strict body size bounds, never persists unauthenticated files,
// and directs browsers back to the app shell.
func handleShareTargetFallback(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxShareTargetFallbackBytes)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var title, text, sharedURL string
	var fileCount int
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "shared payload exceeds fallback limit; use HTTPS PWA service worker for large files")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid multipart share payload")
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
			fileCount = len(r.MultipartForm.File["files"])
		}
		title = r.FormValue("title")
		text = r.FormValue("text")
		sharedURL = r.FormValue("url")
	} else {
		if err := r.ParseForm(); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "shared payload exceeds limit")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid share form payload")
			return
		}
		title = r.FormValue("title")
		text = r.FormValue("text")
		sharedURL = r.FormValue("url")
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"received":      true,
			"serviceWorker": false,
			"fileCount":     fileCount,
			"hasText":       strings.TrimSpace(text) != "" || strings.TrimSpace(title) != "",
			"hasUrl":        strings.TrimSpace(sharedURL) != "",
			"message":       "Share Target requires the HTTPS PWA Service Worker to stage files locally for confirmation.",
		})
		return
	}
	http.Redirect(w, r, "/?share_notice=sw_required", http.StatusSeeOther)
}

// serveStatic serves files embedded under /static/<name>. The directory
// listing of /static/ itself is deliberately 404 so the asset tree is not
// exposed.
func serveStatic(assetsRoot fs.FS) http.HandlerFunc {
	files := http.StripPrefix("/static", http.FileServer(http.FS(assetsRoot)))
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireGetHead(w, r) {
			return
		}
		if r.URL.Path == "/static/" || r.URL.Path == "/static" {
			serveNotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	}
}

// serveNotFound answers unknown paths with a JSON 404.
func serveNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "not found")
}

// requireGetHead allows GET and HEAD; anything else gets a 405 response
// with an Allow header, and the caller must stop handling the request.
func requireGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	writeError(w, http.StatusMethodNotAllowed, "method not allowed; use GET")
	return false
}

// writeJSON writes a JSON response body.
func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// writeUnauthorized answers 401 with a stable code for the session outcome.
func writeUnauthorized(w http.ResponseWriter, err error) {
	code := "invalid_token"
	switch {
	case errors.Is(err, session.ErrExpired):
		code = "session_expired"
	case errors.Is(err, session.ErrRevoked):
		code = "session_revoked"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized", "code": code})
}

// writeError writes a JSON error response akin to http.Error, with nosniff
// protection included.
func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeErrorCode(w http.ResponseWriter, status int, msg, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": code})
}

type textSendRequest struct {
	Content string `json:"content"`
	Text    string `json:"text"`
}

func handleTextMessageSend(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if svcs.TextMessages == nil {
			writeError(w, http.StatusNotFound, "text messaging unavailable")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, textmsg.MaxContentBytes+1024))
		if err != nil {
			writeError(w, http.StatusBadRequest, "reading message body")
			return
		}

		if !utf8.Valid(body) {
			writeError(w, http.StatusBadRequest, "invalid UTF-8 content")
			return
		}

		var req textSendRequest
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid message JSON")
			return
		}

		content := req.Content
		if content == "" && req.Text != "" {
			content = req.Text
		}

		msg, err := svcs.TextMessages.Add(sess.Key(), "phone", content)
		if err != nil {
			switch {
			case errors.Is(err, textmsg.ErrEmptyContent):
				writeError(w, http.StatusBadRequest, "empty message")
			case errors.Is(err, textmsg.ErrContentTooLarge):
				writeError(w, http.StatusRequestEntityTooLarge, "message exceeds 64 KiB")
			case errors.Is(err, textmsg.ErrInvalidUTF8):
				writeError(w, http.StatusBadRequest, "invalid UTF-8 content")
			default:
				writeError(w, http.StatusInternalServerError, "failed to save message")
			}
			return
		}

		svcs.EmitPersonal(sess.Key(), events.TypeTextMessage, msg)
		writeJSON(w, http.StatusCreated, msg)
	}
}

func handleTextMessageList(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if svcs.TextMessages == nil {
			writeJSON(w, http.StatusOK, map[string]any{"messages": []textmsg.Message{}})
			return
		}

		msgs := svcs.TextMessages.List(sess.Key())
		writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
	}
}

func publishClipboardItemToTrusted(svcs *Services, excludeDeviceID string, item clipboard.SyncItem) {
	if svcs == nil || svcs.Events == nil {
		return
	}
	if svcs.Sessions != nil {
		for _, s := range svcs.Sessions.ActiveSessions() {
			devID := s.DeviceID()
			if devID == "" || devID == excludeDeviceID {
				continue
			}
			if svcs.Devices != nil {
				if _, ok := svcs.Devices.Get(devID); !ok {
					continue
				}
			}
			svcs.Events.PublishPersonal(s.Key(), events.TypeClipboardUpdated, item)
		}
	}
	svcs.Events.PublishDesktop(events.TypeClipboardUpdated, item)
}

func refreshClipboardAuthorizedPeers(svcs *Services) {
	if svcs == nil || svcs.Clipboard == nil {
		return
	}
	hasTrusted := false
	if svcs.Sessions != nil {
		for _, s := range svcs.Sessions.ActiveSessions() {
			devID := s.DeviceID()
			if devID == "" {
				continue
			}
			if svcs.Devices == nil {
				hasTrusted = true
				break
			}
			if _, ok := svcs.Devices.Get(devID); ok {
				hasTrusted = true
				break
			}
		}
	}
	svcs.Clipboard.SetActiveAuthorizedPeers(hasTrusted)
}

func requireTrustedClipboardDevice(w http.ResponseWriter, r *http.Request, svcs *Services) (devices.Device, bool) {
	sess := sessionFrom(r)
	if sess == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return devices.Device{}, false
	}
	devID := sess.DeviceID()
	if devID == "" || svcs == nil || svcs.Devices == nil {
		writeErrorCode(w, http.StatusForbidden, "Automatic clipboard sync is restricted to paired trusted devices", "trusted_device_required")
		return devices.Device{}, false
	}
	dev, ok := svcs.Devices.Get(devID)
	if !ok {
		writeErrorCode(w, http.StatusUnauthorized, "This device is no longer trusted", "device_revoked")
		return devices.Device{}, false
	}
	return dev, true
}

func handleClipboardGet(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireTrustedClipboardDevice(w, r, svcs); !ok {
			return
		}
		if svcs.Clipboard == nil {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "supported": false})
			return
		}
		st := svcs.Clipboard.Status()
		resp := map[string]any{
			"enabled":             st.Enabled,
			"paused":              st.Paused,
			"watching":            st.Watching,
			"supported":           st.Supported,
			"backendName":         st.BackendName,
			"concealedFilterSafe": st.ConcealedFilterSafe,
			"unsupportedReason":   st.UnsupportedReason,
			"lastSyncAt":          st.LastSyncAt,
			"lastOrigin":          st.LastOrigin,
			"lastSizeBytes":       st.LastSizeBytes,
			"lastSkippedReason":   st.LastSkippedReason,
		}
		if item, hasItem := svcs.Clipboard.Latest(); hasItem {
			resp["latest"] = item
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleClipboardPush(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dev, ok := requireTrustedClipboardDevice(w, r, svcs)
		if !ok {
			return
		}
		if svcs.Clipboard == nil || !svcs.Clipboard.Enabled() {
			writeErrorCode(w, http.StatusForbidden, "Automatic clipboard sync is disabled on this desktop", "clipboard_sync_disabled")
			return
		}
		if svcs.Clipboard.Paused() {
			writeErrorCode(w, http.StatusConflict, "Automatic clipboard sync is currently paused on this desktop", "clipboard_sync_paused")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, clipboard.MaxContentBytes+2048))
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "clipboard payload exceeds 64 KiB limit")
			return
		}
		if !utf8.Valid(raw) {
			writeError(w, http.StatusBadRequest, "clipboard content must be valid UTF-8 text")
			return
		}
		var req struct {
			Content string `json:"content"`
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid clipboard JSON payload")
			return
		}
		item, applied, err := svcs.Clipboard.ReceiveRemote(r.Context(), dev.ID, dev.Name, req.Content)
		if err != nil {
			switch {
			case errors.Is(err, clipboard.ErrPayloadTooLarge):
				writeErrorCode(w, http.StatusRequestEntityTooLarge, "clipboard content exceeds 64 KiB limit", "clipboard_too_large")
			case errors.Is(err, clipboard.ErrInvalidUTF8), errors.Is(err, clipboard.ErrEmptyContent):
				writeError(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, clipboard.ErrDisabled):
				writeErrorCode(w, http.StatusForbidden, "Automatic clipboard sync is disabled", "clipboard_sync_disabled")
			case errors.Is(err, clipboard.ErrPaused):
				writeErrorCode(w, http.StatusConflict, "Automatic clipboard sync is paused", "clipboard_sync_paused")
			default:
				writeError(w, http.StatusInternalServerError, "clipboard sync failed")
			}
			return
		}
		if applied {
			publishClipboardItemToTrusted(svcs, dev.ID, item)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"applied": applied,
			"item":    item,
		})
	}
}

// ---- Trusted Devices Pairing & Management Handlers ----

func handlePairChallenge(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Pairing == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			ClientPublicKey  string `json:"clientPublicKey"`
			ClientCommitment string `json:"clientCommitment"`
		}
		if !decodeControlJSON(w, r, &req, "invalid pairing challenge payload", rejectUnknownFields) {
			return
		}
		if req.ClientPublicKey == "" || req.ClientCommitment == "" {
			writeError(w, http.StatusBadRequest, "clientPublicKey and clientCommitment are required")
			return
		}

		sessDigest := sess.Digest()
		resp, err := svcs.Pairing.InitChallenge(sessDigest[:], req.ClientPublicKey, req.ClientCommitment)
		if err != nil {
			switch {
			case errors.Is(err, devices.ErrPairingLocked):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_locked",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrPairingInProgress):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_in_progress",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrPairingInProgress):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_in_progress",
					"error": "Another pairing attempt is currently in progress",
				})
			case errors.Is(err, devices.ErrInvalidKey), errors.Is(err, devices.ErrInvalidCommitment):
				writeError(w, http.StatusBadRequest, err.Error())
			default:
				writeError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}

		writeJSON(w, http.StatusOK, resp)
	}
}

func handlePairReveal(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Pairing == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			PairingNonce       string `json:"pairingNonce"`
			ClientEphemeralKey string `json:"clientEphemeralKey"`
			ClientSalt         string `json:"clientSalt"`
		}
		if !decodeControlJSON(w, r, &req, "invalid pairing reveal payload", rejectUnknownFields) {
			return
		}

		sessDigest := sess.Digest()
		resp, err := svcs.Pairing.Reveal(sessDigest[:], req.PairingNonce, req.ClientEphemeralKey, req.ClientSalt)
		if err != nil {
			switch {
			case errors.Is(err, devices.ErrPairingLocked):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_locked",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrPairingInProgress):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_in_progress",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrInvalidCommitment):
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"code":  "invalid_commitment",
					"error": "invalid client commitment opening",
				})
			case errors.Is(err, devices.ErrWrongPairingState):
				writeJSON(w, http.StatusConflict, map[string]string{
					"code":  "wrong_state",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrPairingExpired):
				writeJSON(w, http.StatusNotFound, map[string]string{
					"code":  "pairing_expired",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrSASDerivationExhausted):
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
					"code":  "sas_derivation_exhaustion",
					"error": err.Error(),
				})
			default:
				writeError(w, http.StatusBadRequest, err.Error())
			}
			return
		}

		writeJSON(w, http.StatusOK, resp)
	}
}

func handlePairRequest(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Pairing == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			DeviceName      string `json:"deviceName"`
			ClientPublicKey string `json:"clientPublicKey"`
			PairingNonce    string `json:"pairingNonce"`
			ClientProof     string `json:"clientProof"`
		}
		if !decodeControlJSON(w, r, &req, "invalid pairing request payload", rejectUnknownFields) {
			return
		}

		sessDigest := sess.Digest()
		reqID, decisionChan, expiresAt, err := svcs.Pairing.PrepareApproval(
			sessDigest[:], req.DeviceName, req.ClientPublicKey, req.PairingNonce, req.ClientProof,
		)
		if err != nil {
			switch {
			case errors.Is(err, devices.ErrPairingLocked):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_locked",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrPairingInProgress):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{
					"code":  "pairing_in_progress",
					"error": err.Error(),
				})
			case errors.Is(err, devices.ErrWrongPairingState):
				writeJSON(w, http.StatusConflict, map[string]string{
					"code":  "handshake_not_ready",
					"error": "pairing challenge has not completed reveal phase",
				})
			case errors.Is(err, devices.ErrPairingExpired):
				writeJSON(w, http.StatusConflict, map[string]string{
					"code":  "pairing_expired",
					"error": "pairing challenge expired or not found",
				})
			case errors.Is(err, devices.ErrInvalidSignature):
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"code":  "invalid_signature",
					"error": "client proof signature verification failed",
				})
			default:
				writeError(w, http.StatusBadRequest, err.Error())
			}
			return
		}

		// Wait for desktop operator approval without holding coordinator lock
		remaining := time.Until(expiresAt)
		if remaining <= 0 {
			remaining = 100 * time.Millisecond
		}

		select {
		case approved := <-decisionChan:
			resp, completeErr := svcs.Pairing.CompleteEnrollment(reqID, approved)
			if completeErr != nil {
				if errors.Is(completeErr, devices.ErrPairingDenied) {
					writeJSON(w, http.StatusForbidden, map[string]string{
						"code":  "pairing_denied",
						"error": completeErr.Error(),
					})
					return
				}
				writeError(w, http.StatusBadRequest, completeErr.Error())
				return
			}
			writeJSON(w, http.StatusOK, resp)

		case <-time.After(remaining):
			svcs.Pairing.CancelRequest(reqID)
			writeJSON(w, http.StatusConflict, map[string]string{
				"code":  "pairing_expired",
				"error": "pairing challenge expired waiting for host approval",
			})

		case <-r.Context().Done():
			svcs.Pairing.CancelRequest(reqID)
			return
		}
	}
}

func handlePairRearm(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Pairing == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		svcs.Pairing.ReArmPairing()
		writeJSON(w, http.StatusOK, map[string]string{"status": "rearmed"})
	}
}

func handleAuthChallenge(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Devices == nil || svcs.HostIdentity == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			DeviceID string `json:"deviceId"`
		}
		if !decodeControlJSON(w, r, &req, "invalid auth challenge request", rejectUnknownFields) {
			return
		}
		if _, exists := svcs.Devices.Get(req.DeviceID); !exists {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"code":  "device_not_found",
				"error": "device not enrolled",
			})
			return
		}

		nonce, ts, err := svcs.Devices.CreateTransferChallenge(svcs.HostIdentity.HostID, req.DeviceID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		chalPayload := devices.BuildSrvChalPayload(svcs.HostIdentity.HostID, req.DeviceID, nonce, ts)
		sig := svcs.HostIdentity.Sign(chalPayload)

		writeJSON(w, http.StatusOK, map[string]any{
			"hostId":        svcs.HostIdentity.HostID,
			"deviceId":      req.DeviceID,
			"transferNonce": nonce,
			"timestamp":     ts,
			"hostSignature": sig,
		})
	}
}

func handleDevicesList(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Devices == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		list := svcs.Devices.List()
		writeJSON(w, http.StatusOK, list)
	}
}

func handleDeviceRemove(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Devices == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		if err := svcs.Devices.Remove(id); err != nil {
			if errors.Is(err, devices.ErrDeviceNotFound) {
				writeError(w, http.StatusNotFound, "device not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if svcs.Sessions != nil {
			for _, key := range svcs.Sessions.RevokeByDeviceID(id) {
				if svcs.Events != nil {
					svcs.Events.CloseSession(key, "device_revoked")
				}
			}
		}
		refreshClipboardAuthorizedPeers(svcs)
		writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	}
}

func handleDeviceSetAutoApprove(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Devices == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		var req struct {
			AutoApprove bool `json:"autoApprove"`
		}
		if !decodeControlJSON(w, r, &req, "invalid request body", rejectUnknownFields) {
			return
		}
		if err := svcs.Devices.SetAutoApprove(id, req.AutoApprove); err != nil {
			if errors.Is(err, devices.ErrDeviceNotFound) {
				writeError(w, http.StatusNotFound, "device not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "autoApprove": req.AutoApprove})
	}
}

func handleDeviceSetPolicy(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Devices == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		var policy devices.DevicePolicy
		if !decodeControlJSON(w, r, &policy, "invalid request body", rejectUnknownFields) {
			return
		}
		if err := svcs.Devices.SetDevicePolicy(id, policy); err != nil {
			if errors.Is(err, devices.ErrDeviceNotFound) {
				writeError(w, http.StatusNotFound, "device not found")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "policy": policy})
	}
}

func handleVisibilityGet(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svcs == nil || svcs.Visibility == nil {
			writeJSON(w, http.StatusOK, devices.VisibilityState{
				Mode:                    devices.VisibilityTrustedOnly,
				PreviousRestrictiveMode: devices.VisibilityTrustedOnly,
			})
			return
		}
		writeJSON(w, http.StatusOK, svcs.Visibility.Evaluate())
	}
}

func clientIPFromRequest(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func handleConnectCode(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if svcs == nil || svcs.ShortCodes == nil || svcs.Sessions == nil {
			writeError(w, http.StatusNotFound, "connection codes unavailable")
			return
		}
		if svcs.Visibility != nil && svcs.Visibility.Evaluate().QRSharingPaused {
			writeErrorCode(w, http.StatusForbidden, "QR and code sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if !decodeControlJSON(w, r, &req, "invalid connection code request", rejectUnknownFields) {
			return
		}
		redemption, err := svcs.ShortCodes.Redeem(clientIPFromRequest(r), req.Code)
		if err != nil {
			var rateErr *session.ShortCodeRateLimitError
			if errors.As(err, &rateErr) {
				secs := int(math.Ceil(rateErr.RetryAfter.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeErrorCode(w, http.StatusTooManyRequests, rateErr.Error(), "code_rate_limited")
				return
			}
			switch {
			case errors.Is(err, session.ErrShortCodeExpired):
				writeErrorCode(w, http.StatusGone, "That connection code expired. Regenerate a new code on the Flitnix desktop.", "code_expired")
			case errors.Is(err, session.ErrShortCodeUsed):
				writeErrorCode(w, http.StatusConflict, "That connection code has already been used. Regenerate a new code on the Flitnix desktop.", "code_used")
			default:
				writeErrorCode(w, http.StatusUnauthorized, "Invalid 6-digit connection code. Check the code on the Flitnix desktop and try again.", "code_invalid")
			}
			return
		}

		parentActive := false
		for _, s := range svcs.Sessions.ActiveSessions() {
			if s.Key() == redemption.SessionKey {
				parentActive = true
				break
			}
		}
		if !parentActive {
			writeErrorCode(w, http.StatusUnauthorized, "That desktop transfer session has ended.", "session_revoked")
			return
		}

		newSess, err := svcs.Sessions.Create()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "could not establish transfer session")
			return
		}
		svcs.ShortCodes.TrackChildSession(redemption.SessionKey, newSess.Key())
		svcs.RecordContact("connect-code")

		hostID := ""
		if svcs.HostIdentity != nil {
			hostID = svcs.HostIdentity.HostID
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"token":      newSess.Token(),
			"sessionKey": newSess.Key(),
			"expiresAt":  newSess.ExpiresAt(),
			"hostId":     hostID,
		})
	}
}
