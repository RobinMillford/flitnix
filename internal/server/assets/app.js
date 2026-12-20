/* Flitnix phone page — plain JavaScript, no external scripts.
 *
 * Session token handling: the token arrives only in the URL fragment
 * (#43-char-base64url). It is copied into a closure variable and the
 * fragment is scrubbed from the address bar immediately. It is never
 * stored, never logged, and never placed in a query string; every API
 * call carries it as a Bearer header.
 */
(function () {
  "use strict";

  var TOKEN_RE = /^[A-Za-z0-9_-]{43}$/;
  var POLL_MS = 1200;           // approval polling cadence (fallback when SSE unavailable)
  var POLL_BACKOFF_MAX_MS = 5000; // ceiling for retry delay after a failed poll
  var SSE_BACKUP_POLL_MS = 10000; // slow safety-net poll when SSE is connected
  var PROGRESS_POLL_MS = 500;   // download progress cadence while it is live
  var SSE_PROGRESS_BACKUP_MS = 5000; // slow safety-net poll for downloads when SSE is connected
  var MAX_PROGRESS_FAILURES = 20; // consecutive failed progress polls before giving up
  var PAINT_MIN_MS = 200;       // upload progress repaint throttle
  var CANCEL_RETRIES = 3;       // DELETE attempts before showing the real state
  var MAX_AUTO_RETRIES = 12;    // bounded automatic reconnect attempts on transient drops
  var RETRY_BASE_MS = 1000;     // 1s, 2s, 4s, 8s, 15s jittered exponential backoff
  var RETRY_MAX_MS = 15000;
  var MAX_AUTO_RETRY_WAIT_MS = 5 * 60 * 1000; // matches Go: MaxAutoRetryWait
  var FIREFOX_LARGE_UPLOAD_BYTES = 256 * 1024 * 1024;

  // ------------------------------------------------------------------
  // Token: read once, then scrub the fragment.
  // ------------------------------------------------------------------
  var token = null;
  var requestedDeviceId = null;
  var remoteConfig = null;
  var remoteTunnel = null;
  var remoteConnectPromise = null;
  var frag = window.location.hash || "";
  if (frag.length > 1) {
    var cand = frag.slice(1);
    try { cand = decodeURIComponent(cand); } catch (err) { /* keep raw */ }
    var parts = cand.split("&");
    var firstPart = parts[0] || "";
    if (TOKEN_RE.test(firstPart)) {
      token = firstPart;
      if (parts.length > 1) {
        var rParams = new URLSearchParams(parts.slice(1).join("&"));
        if (rParams.get("sig")) {
          remoteConfig = {
            roomId: rParams.get("r") || "",
            signalingUrl: rParams.get("sig") || "",
            hostPubHex: rParams.get("hp") || "",
            hostId: rParams.get("hi") || "",
            signalingAuthToken: rParams.get("sat") || "",
            stunUrls: rParams.get("stun") ? rParams.get("stun").split(",").filter(Boolean) : []
          };
        }
      }
    } else if (cand.indexOf("device=") === 0) {
      requestedDeviceId = cand.slice(7).split("&")[0] || null;
    }
  }

  function diagnoseUpload(kind, job) {
    if (!window.console || typeof window.console.info !== "function") return;
    window.console.info("flitnix upload", {
      kind: kind, phase: job.phase, size: job.size,
      computable: job.size > 0
    });
  }

  function firefoxLargeUploadWarning(bytes) {
    return /Firefox/i.test(navigator.userAgent || "") &&
      bytes >= FIREFOX_LARGE_UPLOAD_BYTES;
  }
  if (token && frag) {
    // One-time use: the link disappears from the address bar (and from any
    // "reopen tab" paste target) the moment the page takes the token.
    window.history.replaceState(null, "",
      window.location.pathname + window.location.search);
  }

  // Handshake ping to verify phone-to-desktop reachability
  fetch("/ping").catch(function () {});

  // ------------------------------------------------------------------
  // Handles
  // ------------------------------------------------------------------
  var statusEl = document.getElementById("status");
  var statusText = statusEl ? statusEl.querySelector(".status__text") : null;
  var pinUnlockCard = document.getElementById("pin-unlock-card");
  var pinUnlockForm = document.getElementById("pin-unlock-form");
  var pinUnlockInput = document.getElementById("pin-unlock-input");
  var pinUnlockBtn = document.getElementById("pin-unlock-btn");
  var pinUnlockError = document.getElementById("pin-unlock-error");
  var flowEl = document.getElementById("flow");
  var rescanCard = document.getElementById("rescan");
  var rescanText = document.getElementById("rescan-text");
  var connectCodeForm = document.getElementById("connect-code-form");
  var connectCodeInput = document.getElementById("connect-code-input");
  var connectCodeBtn = document.getElementById("connect-code-btn");
  var connectCodeError = document.getElementById("connect-code-error");
  var reconnectPanel = document.getElementById("reconnect-panel");
  var reconnectLabel = document.getElementById("reconnect-label");
  var reconnectBtn = document.getElementById("reconnect-btn");
  var reconnectForgetBtn = document.getElementById("reconnect-forget-btn");
  var reconnectError = document.getElementById("reconnect-error");
  var trustPanel = document.getElementById("trust-panel");
  var trustBadge = document.getElementById("trust-badge");
  var trustDesc = document.getElementById("trust-desc");
  var pairControls = document.getElementById("pair-controls");
  var pairDeviceNameInput = document.getElementById("pair-device-name");
  var pairStartBtn = document.getElementById("pair-start-btn");
  var pairSasBox = document.getElementById("pair-sas-box");
  var pairSasCode = document.getElementById("pair-sas-code");
  var pairStatusText = document.getElementById("pair-status-text");
  var pairedInfoBox = document.getElementById("paired-info-box");
  var pairedMetaText = document.getElementById("paired-meta-text");
  var copyReconnectBtn = document.getElementById("copy-reconnect-btn");
  var unpairLocalBtn = document.getElementById("unpair-local-btn");
  var pairError = document.getElementById("pair-error");
  var pickBtn = document.getElementById("pick-btn");
  var pickFolderBtn = document.getElementById("pick-folder-btn");
  var mediaPresetSelect = document.getElementById("media-preset-select");
  var mediaPresetWarning = document.getElementById("media-preset-warning");
  var fileInput = document.getElementById("file-input");
  var folderInput = document.getElementById("folder-input");
  var queueEl = document.getElementById("queue");
  var filesEl = document.getElementById("files");
  var filesEmptyEl = document.getElementById("files-empty");
  var filesToolbarEl = document.getElementById("files-toolbar");
  var filesSearchInput = document.getElementById("files-search");
  var filesFilterPills = document.getElementById("files-filter-pills");
  var folderNavEl = document.getElementById("folder-nav");
  var refreshBtn = document.getElementById("refresh-btn");
  var downloadSelectedBtn = document.getElementById("download-selected-btn");
  var themeSelectEl = document.getElementById("mobile-theme-select");
  var filesRefreshGeneration = 0;
  var cachedSharedSources = [];
  var filesSearchQuery = "";
  var filesFilterCategory = "all";
  var browseState = {
    source: null,
    prefix: "",
    items: [],
    totalEntries: 0,
    hasMore: false,
    nextCursor: null,
    selected: {},
    itemNames: {}
  };

  var textForm = document.getElementById("text-form");
  var textInput = document.getElementById("text-input");
  var textSendBtn = document.getElementById("text-send-btn");
  var textMessagesEl = document.getElementById("text-messages");
  var textCharCount = document.getElementById("text-char-count");
  var clipboardBadge = document.getElementById("clipboard-sync-badge");
  var clipboardDesc = document.getElementById("clipboard-sync-desc");
  var clipboardPushBtn = document.getElementById("clipboard-push-btn");
  var clipboardCopyLatestBtn = document.getElementById("clipboard-copy-latest-btn");
  var clipboardLatestPreview = document.getElementById("clipboard-latest-preview");
  var clipboardLatestItem = null;
  var textMessagesCache = [];
  var textPollTimer = null;

  var appState = { ended: false, queuePaused: false };
  var sessionHints = {
    theme: "system",
    locale: "system",
    conflictPolicy: "keep_both",
    concurrency: 4,
    concurrencyMode: "auto"
  };

  var SMALL_FILE_THRESHOLD = 10 * 1024 * 1024;
  var LARGE_FILE_THRESHOLD = 100 * 1024 * 1024;
  var queuePauseBtn = document.getElementById("queue-pause-btn");

  function syncQueuePauseBtn() {
    if (!queuePauseBtn) return;
    var hasWork = activeBatch || queue.some(function (j) { return !j.removed && (j.phase === "queued" || j.phase === "waiting" || j.phase === "sending" || j.phase === "paused"); });
    queuePauseBtn.hidden = !hasWork;
    queuePauseBtn.textContent = appState.queuePaused ? "Resume queue" : "Pause queue";
  }

  if (queuePauseBtn) {
    queuePauseBtn.addEventListener("click", function () {
      if (!token || appState.ended) return;
      var endpoint = appState.queuePaused ? "/api/queue/resume" : "/api/queue/pause";
      queuePauseBtn.disabled = true;
      api(endpoint, { method: "POST" }).then(function (snap) {
        appState.queuePaused = !!(snap && snap.paused);
        syncQueuePauseBtn();
        if (!appState.queuePaused && activeBatch) {
          watchBatch();
        }
      }).catch(function () {}).finally(function () {
        queuePauseBtn.disabled = false;
      });
    });
  }

  var THEME_STORAGE_KEY = "flitnix_mobile_theme";
  var localeCatalog = {};
  var loadedLocaleCode = "";

  function lookupI18nKey(obj, key) {
    if (!obj || !key) return undefined;
    var parts = String(key).split(".");
    var cur = obj;
    for (var i = 0; i < parts.length; i++) {
      if (cur && typeof cur === "object" && Object.prototype.hasOwnProperty.call(cur, parts[i])) {
        cur = cur[parts[i]];
      } else {
        return undefined;
      }
    }
    return typeof cur === "string" ? cur : undefined;
  }

  function tr(key, fallback) {
    var v = lookupI18nKey(localeCatalog, key);
    return typeof v === "string" ? v : fallback;
  }

  function applyLocaleToDOM() {
    if (typeof document === "undefined") return;
    var nodes = document.querySelectorAll("[data-i18n]");
    for (var i = 0; i < nodes.length; i++) {
      var k = nodes[i].getAttribute("data-i18n");
      var v = lookupI18nKey(localeCatalog, k);
      if (v) nodes[i].textContent = v;
    }
    var pNodes = document.querySelectorAll("[data-i18n-placeholder]");
    for (var j = 0; j < pNodes.length; j++) {
      var pk = pNodes[j].getAttribute("data-i18n-placeholder");
      var pv = lookupI18nKey(localeCatalog, pk);
      if (pv) pNodes[j].setAttribute("placeholder", pv);
    }
  }

  function resolveLocaleCode(pref) {
    var lang = pref && pref !== "system" ? pref : (typeof navigator !== "undefined" ? (navigator.language || "en") : "en");
    lang = String(lang).trim().toLowerCase().replace("_", "-");
    if (!/^[a-z]{2}(-[a-z0-9]{1,8})?$/.test(lang)) return "en";
    return lang.split("-")[0] || "en";
  }

  function loadMobileLocale(pref) {
    var code = resolveLocaleCode(pref);
    if (code === loadedLocaleCode) return Promise.resolve();
    loadedLocaleCode = code;
    return fetch("/static/locales/" + encodeURIComponent(code) + ".json", { cache: "no-store" })
      .then(function (r) {
        if (!r.ok && code !== "en") {
          return fetch("/static/locales/en.json", { cache: "no-store" });
        }
        return r;
      })
      .then(function (r) { return r && r.ok ? r.json() : null; })
      .then(function (dict) {
        if (dict && typeof dict === "object") {
          localeCatalog = dict;
          applyLocaleToDOM();
        }
      })
      .catch(function () {});
  }

  function applyMobileTheme(pref, persistLocal) {
    var mode = pref === "light" || pref === "dark" ? pref : "system";
    var root = document.documentElement;
    if (mode === "system") {
      root.removeAttribute("data-theme");
    } else {
      root.setAttribute("data-theme", mode);
    }
    var metaTheme = document.querySelector('meta[name="theme-color"]');
    if (metaTheme) {
      var isLight = mode === "light" || (mode === "system" && typeof window !== "undefined" && window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches);
      metaTheme.setAttribute("content", isLight ? "#f4f7fb" : "#07111f");
    }
    if (themeSelectEl && themeSelectEl.value !== mode) {
      themeSelectEl.value = mode;
    }
    if (persistLocal) {
      try { localStorage.setItem(THEME_STORAGE_KEY, mode); } catch (e) {}
    }
  }

  (function initMobileThemeAndLocale() {
    var saved = "";
    try { saved = localStorage.getItem(THEME_STORAGE_KEY) || ""; } catch (e) {}
    applyMobileTheme(saved || "system", false);
    if (themeSelectEl) {
      themeSelectEl.addEventListener("change", function () {
        applyMobileTheme(themeSelectEl.value, true);
      });
    }
    if (typeof window !== "undefined" && window.matchMedia) {
      try {
        window.matchMedia("(prefers-color-scheme: light)").addEventListener("change", function () {
          var cur = "";
          try { cur = localStorage.getItem(THEME_STORAGE_KEY) || ""; } catch (e) {}
          if (!cur || cur === "system") applyMobileTheme("system", false);
        });
      } catch (e) {}
    }
    loadMobileLocale("system");
  })();

  function fetchSessionInfo() {
    if (!token || appState.ended) return Promise.resolve(sessionHints);
    return api("/api/session-info").then(function (info) {
      if (info && typeof info === "object") {
        sessionHints = info;
        var hasLocalTheme = false;
        try { hasLocalTheme = !!localStorage.getItem(THEME_STORAGE_KEY); } catch (e) {}
        if (!hasLocalTheme && info.theme) {
          applyMobileTheme(info.theme, false);
        }
        if (info.locale) {
          loadMobileLocale(info.locale);
        }
      }
      return sessionHints;
    }).catch(function () {
      return sessionHints;
    });
  }

  function computeFileSHA256Hex(file) {
    if (!file) return Promise.resolve("");
    var chunkSize = 2 * 1024 * 1024;
    if (file.size <= 16 * 1024 * 1024 && typeof crypto !== "undefined" && crypto.subtle && typeof crypto.subtle.digest === "function" && typeof file.arrayBuffer === "function") {
      return file.arrayBuffer().then(function (buf) {
        return crypto.subtle.digest("SHA-256", buf);
      }).then(function (hashBuf) {
        var arr = new Uint8Array(hashBuf);
        var hex = "";
        for (var i = 0; i < arr.length; i++) {
          hex += (arr[i] < 16 ? "0" : "") + arr[i].toString(16);
        }
        return hex;
      }).catch(function () { return ""; });
    }
    if (typeof sha256 === "undefined" || typeof sha256.create !== "function" || typeof file.slice !== "function") {
      return Promise.resolve("");
    }
    var hasher = sha256.create();
    var offset = 0;
    function nextSlice() {
      if (offset >= file.size) {
        return Promise.resolve(hasher.hex());
      }
      var end = Math.min(file.size, offset + chunkSize);
      var blob = file.slice(offset, end);
      offset = end;
      if (typeof blob.arrayBuffer === "function") {
        return blob.arrayBuffer().then(function (buf) {
          hasher.update(new Uint8Array(buf));
          return nextSlice();
        });
      }
      return new Promise(function (resolve) {
        var reader = new FileReader();
        reader.onload = function () {
          hasher.update(new Uint8Array(reader.result));
          resolve(nextSlice());
        };
        reader.onerror = function () { resolve(""); };
        reader.readAsArrayBuffer(blob);
      });
    }
    return nextSlice().catch(function () { return ""; });
  }
  var queue = [];      // upload jobs, FIFO
  var pumpBusy = false; // one upload in flight at a time
  var activeBatch = null;
  var activeSharedThumbUrls = [];
  var activePreviewModalUrl = null;
  var previewModalEl = document.getElementById("mobile-preview-modal");
  var previewModalTitle = document.getElementById("mobile-preview-title");
  var previewModalMeta = document.getElementById("mobile-preview-meta");
  var previewModalStage = document.getElementById("mobile-preview-stage");
  var previewModalClose = document.getElementById("mobile-preview-close");

  function classifyMediaName(name) {
    var s = String(name || "").trim();
    var dot = s.lastIndexOf(".");
    var ext = dot >= 0 ? s.slice(dot + 1).toLowerCase() : "";
    if (ext === "svg" || ext === "svgz" || ext === "html" || ext === "htm" || ext === "xhtml") {
      return { category: "unsupported", thumbSupported: false, previewSupported: false, ext: ext.toUpperCase() || "FILE" };
    }
    if (ext === "jpg" || ext === "jpeg" || ext === "png" || ext === "webp") {
      return { category: "image", thumbSupported: true, previewSupported: true, ext: ext.toUpperCase() };
    }
    if (ext === "mp4" || ext === "m4v" || ext === "webm" || ext === "mov") {
      return { category: "video", thumbSupported: false, previewSupported: true, ext: ext.toUpperCase() };
    }
    if (ext === "mp3" || ext === "wav" || ext === "ogg" || ext === "m4a" || ext === "flac" || ext === "aac") {
      return { category: "audio", thumbSupported: false, previewSupported: true, ext: ext.toUpperCase() };
    }
    if (ext === "pdf") {
      return { category: "pdf", thumbSupported: false, previewSupported: true, ext: "PDF" };
    }
    if (ext === "txt" || ext === "md" || ext === "csv" || ext === "json" || ext === "log" || ext === "yaml" || ext === "yml" || ext === "ini" || ext === "conf") {
      return { category: "text", thumbSupported: false, previewSupported: true, ext: ext.toUpperCase() };
    }
    return { category: "unsupported", thumbSupported: false, previewSupported: false, ext: ext ? ext.toUpperCase() : "FILE" };
  }

  function revokeJobThumb(job) {
    if (job && job.thumbUrl) {
      try { URL.revokeObjectURL(job.thumbUrl); } catch (e) {}
      job.thumbUrl = null;
    }
  }

  function revokeSharedThumbUrls() {
    while (activeSharedThumbUrls.length > 0) {
      var u = activeSharedThumbUrls.pop();
      try { URL.revokeObjectURL(u); } catch (e) {}
    }
  }

  function closeMobilePreview() {
    if (previewModalEl) previewModalEl.hidden = true;
    if (previewModalStage) previewModalStage.textContent = "";
    if (activePreviewModalUrl) {
      try { URL.revokeObjectURL(activePreviewModalUrl); } catch (e) {}
      activePreviewModalUrl = null;
    }
  }

  if (previewModalClose) {
    previewModalClose.addEventListener("click", closeMobilePreview);
  }
  if (previewModalEl) {
    previewModalEl.addEventListener("click", function (ev) {
      if (ev.target === previewModalEl) closeMobilePreview();
    });
  }

  function generateAndUploadThumb(job) {
    if (!job || !job.file || !job.batchID || !job.itemID || !token) return;
    if (classifyMediaName(job.name).category !== "image") return;
    if (typeof document === "undefined" || typeof URL === "undefined" || typeof URL.createObjectURL !== "function") return;
    var objUrl = URL.createObjectURL(job.file);
    var img = new Image();
    img.onload = function () {
      try {
        var maxDim = 160;
        var w = img.naturalWidth || img.width || 0;
        var h = img.naturalHeight || img.height || 0;
        if (w <= 0 || h <= 0) { URL.revokeObjectURL(objUrl); return; }
        var scale = Math.min(1, maxDim / Math.max(w, h));
        var dw = Math.max(1, Math.round(w * scale));
        var dh = Math.max(1, Math.round(h * scale));
        var canvas = document.createElement("canvas");
        canvas.width = dw;
        canvas.height = dh;
        var ctx = canvas.getContext("2d");
        if (!ctx) { URL.revokeObjectURL(objUrl); return; }
        ctx.drawImage(img, 0, 0, dw, dh);
        URL.revokeObjectURL(objUrl);
        if (typeof canvas.toBlob !== "function") return;
        canvas.toBlob(function (blob) {
          if (!blob || blob.size <= 0 || blob.size > 32 * 1024 || appState.ended || job.removed) return;
          fetch("/api/batches/" + encodeURIComponent(job.batchID) + "/items/" + encodeURIComponent(job.itemID) + "/thumb", {
            method: "PUT",
            headers: { "Authorization": "Bearer " + token, "Content-Type": "image/jpeg" },
            body: blob
          }).catch(function () {});
        }, "image/jpeg", 0.78);
      } catch (e) {
        try { URL.revokeObjectURL(objUrl); } catch (ignore) {}
      }
    };
    img.onerror = function () {
      try { URL.revokeObjectURL(objUrl); } catch (e) {}
    };
    img.src = objUrl;
  }

  function loadAuthenticatedThumb(imgEl, url, fallbackEl) {
    if (!token || !imgEl) return;
    fetch(url, { headers: { "Authorization": "Bearer " + token } })
      .then(function (resp) {
        if (!resp.ok) throw new Error("no thumb");
        return resp.blob();
      })
      .then(function (blob) {
        if (appState.ended) return;
        var objUrl = URL.createObjectURL(blob);
        activeSharedThumbUrls.push(objUrl);
        imgEl.src = objUrl;
        imgEl.hidden = false;
        if (fallbackEl) fallbackEl.hidden = true;
      })
      .catch(function () {
        if (imgEl) imgEl.hidden = true;
        if (fallbackEl) fallbackEl.hidden = false;
      });
  }

  function openMobilePreview(fileId, itemId, name, size) {
    if (!previewModalEl || !previewModalStage || !token) return;
    closeMobilePreview();
    var info = classifyMediaName(name);
    if (previewModalTitle) previewModalTitle.textContent = name || "Preview";
    if (previewModalMeta) previewModalMeta.textContent = fmtBytes(size || 0) + " · " + info.category;
    previewModalEl.hidden = false;

    if (!info.previewSupported) {
      previewModalStage.textContent = "";
      previewModalStage.appendChild(el("p", "muted", "Preview is not available for this file format."));
      return;
    }

    previewModalStage.textContent = "";
    previewModalStage.appendChild(el("p", "muted", "Loading preview…"));

    var previewUrl = "/api/files/" + encodeURIComponent(fileId) + "/preview" +
      (itemId ? ("?itemId=" + encodeURIComponent(itemId)) : "");
    fetch(previewUrl, { headers: { "Authorization": "Bearer " + token } })
      .then(function (resp) {
        if (!resp.ok) throw new Error("Preview unavailable (" + resp.status + ")");
        if (info.category === "text") {
          return resp.text().then(function (txt) {
            previewModalStage.textContent = "";
            var pre = el("pre", "preview-modal__text", txt);
            previewModalStage.appendChild(pre);
          });
        }
        return resp.blob().then(function (blob) {
          var objUrl = URL.createObjectURL(blob);
          activePreviewModalUrl = objUrl;
          previewModalStage.textContent = "";
          if (info.category === "image") {
            var img = document.createElement("img");
            img.className = "preview-modal__img";
            img.alt = name;
            img.src = objUrl;
            previewModalStage.appendChild(img);
          } else if (info.category === "video") {
            var vid = document.createElement("video");
            vid.className = "preview-modal__video";
            vid.controls = true;
            vid.playsInline = true;
            vid.src = objUrl;
            previewModalStage.appendChild(vid);
          } else if (info.category === "audio") {
            var aud = document.createElement("audio");
            aud.className = "preview-modal__audio";
            aud.controls = true;
            aud.src = objUrl;
            previewModalStage.appendChild(aud);
          } else if (info.category === "pdf") {
            var frame = document.createElement("iframe");
            frame.className = "preview-modal__pdf";
            frame.title = name;
            frame.src = objUrl;
            previewModalStage.appendChild(frame);
          } else {
            previewModalStage.appendChild(el("p", "muted", "Preview is not available for this file format."));
          }
        });
      })
      .catch(function (err) {
        previewModalStage.textContent = "";
        previewModalStage.appendChild(el("p", "muted", (err && err.message) || "Preview unavailable."));
      });
  }

  // ------------------------------------------------------------------
  // Screen Wake Lock & Background Awareness
  // ------------------------------------------------------------------
  var awarenessBanner = document.getElementById("awareness-banner");
  var awarenessBannerText = document.getElementById("awareness-banner-text");
  var awarenessBannerClose = document.getElementById("awareness-banner-close");
  var wakeLockBadge = document.getElementById("wake-lock-badge");
  var wakeLockContainer = document.getElementById("wake-lock-container");
  var bannerTimer = null;

  var isWakeLockSupported = !!(window.isSecureContext && navigator.wakeLock && typeof navigator.wakeLock.request === "function");
  var userWakeLockRequested = false;
  var wakeLockSentinel = null;
  var wakeLockAcquiring = false;
  var wasBackgroundedDuringTransfer = false;
  var activeDownloads = {};
  var activeDownloadPolls = {};

  function showAwarenessBanner(msg) {
    if (!awarenessBanner || !awarenessBannerText) return;
    if (bannerTimer) { clearTimeout(bannerTimer); bannerTimer = null; }
    awarenessBannerText.textContent = msg;
    awarenessBanner.hidden = false;
    bannerTimer = setTimeout(function () {
      if (awarenessBanner) awarenessBanner.hidden = true;
      bannerTimer = null;
    }, 7000);
  }

  function hideAwarenessBanner() {
    if (bannerTimer) { clearTimeout(bannerTimer); bannerTimer = null; }
    if (awarenessBanner) awarenessBanner.hidden = true;
  }

  if (awarenessBannerClose) {
    awarenessBannerClose.addEventListener("click", hideAwarenessBanner);
  }

  function hasActiveTransfers() {
    if (appState.ended) return false;
    if (pumpBusy) return true;
    if (activeBatch && activeBatch.jobs && activeBatch.jobs.some(function (j) {
      return !j.removed && (j.phase === "declaring" || j.phase === "waiting" || j.phase === "sending" || j.phase === "canceling");
    })) return true;
    if (queue && queue.some(function (j) {
      return !j.removed && (j.phase === "queued" || j.phase === "declaring" || j.phase === "waiting" || j.phase === "sending" || j.phase === "canceling");
    })) return true;
    for (var k in activeDownloads) {
      if (activeDownloads.hasOwnProperty(k) && activeDownloads[k]) return true;
    }
    return false;
  }

  function updateAwarenessUI() {
    if (!wakeLockBadge || !wakeLockContainer) return;

    if (!isWakeLockSupported) {
      wakeLockBadge.textContent = "Best-effort";
      wakeLockBadge.className = "badge badge--waiting";
      wakeLockContainer.innerHTML = '<p class="wake-lock-unsupported"><span aria-hidden="true">🔒</span> Screen wake lock requires HTTPS or localhost and is unavailable on this local HTTP connection. Keep this tab open and visible during transfers.</p>';
      return;
    }

    var cb = document.getElementById("wake-lock-cb");
    if (!cb) {
      wakeLockContainer.innerHTML = [
        '<label class="wake-lock-label" for="wake-lock-cb">',
        '  <input type="checkbox" id="wake-lock-cb">',
        '  <span>Keep screen awake during transfer</span>',
        '</label>',
        '<p class="wake-lock-note">Prevents display timeout while transfers are active. Uses more battery. Transfers may still pause if the browser is backgrounded.</p>'
      ].join("");
      cb = document.getElementById("wake-lock-cb");
      if (cb) {
        cb.checked = userWakeLockRequested;
        cb.addEventListener("change", function () {
          userWakeLockRequested = !!cb.checked;
          syncWakeLock();
        });
      }
    } else {
      cb.checked = userWakeLockRequested;
    }

    var active = wakeLockSentinel !== null && !wakeLockSentinel.released;
    var transfersActive = hasActiveTransfers();

    if (active) {
      wakeLockBadge.textContent = "Screen wake active";
      wakeLockBadge.className = "badge badge--approved";
    } else if (userWakeLockRequested) {
      if (wakeLockAcquiring) {
        wakeLockBadge.textContent = "Acquiring wake lock…";
        wakeLockBadge.className = "badge badge--uploading";
      } else {
        wakeLockBadge.textContent = "Screen wake standby";
        wakeLockBadge.className = "badge badge--waiting";
      }
    } else {
      if (transfersActive) {
        wakeLockBadge.textContent = "Active transfer";
        wakeLockBadge.className = "badge badge--uploading";
      } else {
        wakeLockBadge.textContent = "Idle";
        wakeLockBadge.className = "badge badge--waiting";
      }
    }
  }

  function acquireWakeLock() {
    if (!isWakeLockSupported || !userWakeLockRequested) return;
    if (wakeLockSentinel !== null || wakeLockAcquiring) return;
    if (document.visibilityState !== "visible") return;
    if (!hasActiveTransfers()) return;

    wakeLockAcquiring = true;
    updateAwarenessUI();

    navigator.wakeLock.request("screen").then(function (sentinel) {
      wakeLockAcquiring = false;
      wakeLockSentinel = sentinel;
      sentinel.addEventListener("release", function () {
        wakeLockSentinel = null;
        updateAwarenessUI();
      });
      updateAwarenessUI();
    }).catch(function (err) {
      wakeLockAcquiring = false;
      wakeLockSentinel = null;
      if (window.console && typeof window.console.warn === "function") {
        window.console.warn("Screen wake lock request failed:", err);
      }
      updateAwarenessUI();
    });
  }

  function releaseWakeLock() {
    if (wakeLockSentinel !== null) {
      var s = wakeLockSentinel;
      wakeLockSentinel = null;
      try { s.release(); } catch (err) {}
    }
    updateAwarenessUI();
  }

  function syncWakeLock() {
    if (!isWakeLockSupported) {
      updateAwarenessUI();
      return;
    }
    if (userWakeLockRequested && hasActiveTransfers() && document.visibilityState === "visible") {
      acquireWakeLock();
    } else {
      if (wakeLockSentinel !== null) {
        releaseWakeLock();
      } else {
        updateAwarenessUI();
      }
    }
  }

  function wakeAllRetries() {
    var fns = wakeups; wakeups = [];
    fns.forEach(function (fn) { fn(); });
  }

  function autoResumeInterruptedJobs() {
    if (appState.ended || !activeBatch || !Array.isArray(activeBatch.jobs)) return;
    if (appState.queuePaused) return;
    var activeCount = 0;
    var toResume = [];
    for (var i = 0; i < activeBatch.jobs.length; i++) {
      var j = activeBatch.jobs[i];
      if (!j || j.removed) continue;
      if (j.phase === "sending" || j.phase === "resuming" || j.phase === "reconnecting") {
        activeCount++;
      } else if (j.phase === "interrupted" && j.resumable && j.file && !j.cancelRequested) {
        toResume.push(j);
      }
    }
    if (activeCount === 0 && toResume.length > 0) {
      var next = toResume[0];
      next.autoRetries = 0;
      next.reconnectAttempt = 0;
      next.err = null;
      next.phase = "resuming";
      pumpBusy = true;
      paint(next);
      syncWakeLock();
      sendBatchItem(next);
    }
  }

  function reconcileActiveTransfers() {
    wakeAllRetries();
    if (activeBatch && !appState.ended) {
      if (activeBatch.timer) {
        clearTimeout(activeBatch.timer);
        activeBatch.timer = null;
      }
      pollBatch();
    }
    autoResumeInterruptedJobs();
    for (var pid in activeDownloadPolls) {
      if (activeDownloadPolls.hasOwnProperty(pid) && typeof activeDownloadPolls[pid] === "function") {
        try { activeDownloadPolls[pid](); } catch (e) {}
      }
    }
    if (!appState.ended) {
      refreshFiles();
    }
  }

  function onVisibilityChange() {
    if (document.visibilityState === "hidden") {
      if (hasActiveTransfers()) {
        wasBackgroundedDuringTransfer = true;
        if (window.console && typeof window.console.info === "function") {
          window.console.info("Flitnix: browser page moved to background during transfer");
        }
      }
    } else if (document.visibilityState === "visible") {
      if (wasBackgroundedDuringTransfer) {
        wasBackgroundedDuringTransfer = false;
        showAwarenessBanner("Flitnix was moved to the background. Transfer status has been refreshed.");
        reconcileActiveTransfers();
      }
      if (!appState.ended && token && !sseState.active && !sseState.connecting) {
        connectEvents();
      }
      syncWakeLock();
    }
    updateAwarenessUI();
  }

  document.addEventListener("visibilitychange", onVisibilityChange);

  // ------------------------------------------------------------------
  // Small helpers
  // ------------------------------------------------------------------
  function el(tag, className, text) {
    var n = document.createElement(tag);
    if (className) n.className = className;
    if (text != null) n.textContent = text;
    return n;
  }

  function copyToClipboard(text, onSuccess, onFailure) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () {
        if (onSuccess) onSuccess();
      }).catch(function () {
        fallbackCopy(text, onSuccess, onFailure);
      });
      return;
    }
    fallbackCopy(text, onSuccess, onFailure);
  }

  function fallbackCopy(text, onSuccess, onFailure) {
    try {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.style.position = "fixed";
      ta.style.left = "-9999px";
      ta.style.top = "-9999px";
      ta.setAttribute("readonly", "");
      document.body.appendChild(ta);
      ta.focus();
      ta.select();
      var ok = document.execCommand("copy");
      document.body.removeChild(ta);
      if (ok) {
        if (onSuccess) onSuccess();
      } else {
        if (onFailure) onFailure();
      }
    } catch (e) {
      if (onFailure) onFailure(e);
    }
  }

  function fmtBytes(n) {
    if (typeof n !== "number" || !isFinite(n) || n < 0) return "";
    var units = ["B", "KB", "MB", "GB", "TB"];
    var v = n, u = 0;
    while (v >= 1000 && u < units.length - 1) { v /= 1000; u += 1; }
    var digits = u === 0 || v >= 100 ? 0 : v >= 10 ? 1 : 2;
    return v.toFixed(digits) + " " + units[u];
  }

  function fmtEta(seconds) {
    if (typeof seconds !== "number" || !isFinite(seconds) || seconds <= 0) return "< 1s";
    if (seconds < 60) return seconds + "s";
    var m = Math.floor(seconds / 60);
    var s = seconds % 60;
    return m + "m " + (s < 10 ? "0" : "") + s + "s";
  }

  function setStatus(stateName, text) {
    if (statusEl) statusEl.dataset.state = stateName;
    if (statusText) statusText.textContent = text;
  }

  // statusLabel: the one-line status word. The default names a genuine
  // authority-side ending; callers whose cause is not an authority ending
  // (a reload without a pairing token, an unrecognized token) must pass
  // their own so the status never claims a session the server never
  // declared dead.
  function endSession(title, why, statusLabel) {
    if (appState.ended) return;
    appState.ended = true;
    teardownJobs();
    if (statusEl) statusEl.dataset.state = "ended";
    if (statusText) statusText.textContent = statusLabel || "Session ended";
    if (flowEl) flowEl.hidden = true;
    if (rescanCard) {
      var h = rescanCard.querySelector("h2");
      if (h && title) h.textContent = title;
      if (rescanText && why) rescanText.textContent = why;
      rescanCard.hidden = false;
    }
  }

  // A 401 from a token the desktop once issued means the session really ended
  // (idle expiry or revoked on the desktop). Anything else — a dropped network,
  // a 5xx, a timeout — is NOT a session ending and never reaches this path.
  function endUnauthorized(code) {
    if (code === "session_expired") {
      endSession("Session expired",
        "This session expired after sitting idle. Scan the QR code shown on the Flitnix desktop to start a new one.");
      return;
    }
    if (code === "session_revoked") {
      endSession("Session ended",
        "The desktop ended this transfer session. Scan the QR code shown on the Flitnix desktop again to start a fresh one.");
      return;
    }
    // The desktop rejected the token outright: this page is presenting a
    // token it never issued (stale reload, pair-of-sessions confusion). It
    // did NOT end any session, so the wording must not claim it did.
    endSession("Transfer stopped",
      "The desktop did not recognize this session. Open this page again from the QR code shown on the Flitnix desktop.",
      "Pairing required");
  }

  // The desktop is unreachable right now. This is transient: the established
  // session is kept, transfers stay as they are, and polling retries.
  //
  // Each polling loop reports for itself. An upload batch poll (1.2 s, backing
  // off to 5 s) and a download progress poll (0.5 s) run at the same time, so
  // one shared flag let a single successful download poll clear the banner the
  // failing batch poll had just raised — and the reverse. The banner stays up
  // while any loop reports the desktop unreachable, and clears when the last
  // of them gets through again.
  var reconnecting = false;
  var unreachable = {};
  function setReconnecting(on, who) {
    if (appState.ended) return;
    if (on) unreachable[who] = true;
    else delete unreachable[who];
    var lost = Object.keys(unreachable).length > 0;
    if (lost === reconnecting) return;
    reconnecting = lost;
    if (lost) setStatus("reconnecting", "Lost contact with the desktop — retrying…");
    else setStatus("ready", "Connected — pick files to send or download the shared ones");
  }

  // Delay before retry number n (1-based): grows from POLL_MS, bounded.
  function backoffMs(failures) {
    return Math.min(POLL_BACKOFF_MAX_MS, POLL_MS * Math.pow(1.6, Math.max(0, failures - 1)));
  }

  // Wake any waiting poll, upload/download retry, or dormant SSE stream as soon as the network returns.
  var wakeups = [];
  window.addEventListener("offline", function () {
    if (!appState.ended) setReconnecting(true, "network");
  });
  window.addEventListener("online", function () {
    setReconnecting(false, "network");
    wakeAllRetries();
    autoResumeInterruptedJobs();
    if (!appState.ended && token && !sseState.active && !sseState.connecting) {
      if (sseState.reconnectTimer) {
        clearTimeout(sseState.reconnectTimer);
        sseState.reconnectTimer = null;
      }
      connectEvents();
    }
  });
  function waitThen(holder, ms, fn) {
    var done = false;
    function run() {
      if (done) return;
      done = true;
      clearTimeout(holder.timer);
      holder.timer = null;
      var i = wakeups.indexOf(run);
      if (i >= 0) wakeups.splice(i, 1);
      fn();
    }
    holder.timer = setTimeout(run, ms);
    wakeups.push(run);
  }

  // ------------------------------------------------------------------
  // API plumbing (Bearer only — the token never rides in a URL)
  // ------------------------------------------------------------------
  function readBody(res) {
    return res.text().then(function (text) {
      if (!text) return null;
      try { return JSON.parse(text); } catch (err) { return null; }
    });
  }

  function activateRemoteFallback(overrideCfg) {
    var cfg = overrideCfg || remoteConfig;
    if (!cfg || !cfg.signalingUrl || !token || typeof window.FlitnixRemoteWebRTC === "undefined") {
      return Promise.reject(new Error("Remote WebRTC fallback is not configured."));
    }
    if (remoteTunnel && remoteTunnel.connected) {
      return Promise.resolve({ sasCode: remoteTunnel.sasCode, hostId: remoteTunnel.remoteHostId });
    }
    if (remoteConnectPromise) return remoteConnectPromise;
    var tunnel = new window.FlitnixRemoteWebRTC.Tunnel({
      signalingUrl: cfg.signalingUrl,
      roomId: cfg.roomId || "",
      roomSecret: token,
      token: token,
      relayToken: cfg.signalingAuthToken || "",
      hostId: cfg.hostId || "",
      hostPubHex: cfg.hostPubHex || "",
      stunUrls: cfg.stunUrls || [],
      deviceName: "Mobile Browser"
    });
    remoteConnectPromise = tunnel.connect().then(function (res) {
      remoteTunnel = tunnel;
      window.FlitnixRemoteTunnel = tunnel;
      remoteConnectPromise = null;
      setStatus("connected", "Connected via E2E WebRTC (SAS " + res.sasCode + ")");
      showAwarenessBanner("LAN unreachable — using E2E encrypted WebRTC relay (SAS: " + res.sasCode + ").");
      return res;
    }).catch(function (err) {
      remoteConnectPromise = null;
      throw err;
    });
    return remoteConnectPromise;
  }

  function handleApiResponse(res) {
    return readBody(res).then(function (body) {
      if (res.status === 401) { endUnauthorized(body && body.code); }
      if (res.status === 403 && body && body.code === "qr_sharing_paused") {
        setStatus("reconnecting", body.error || "QR sharing is currently paused by the host");
      }
      if (res.status === 403 && body && body.code === "pin_required") {
        if (flowEl) flowEl.hidden = true;
        if (pinUnlockCard) pinUnlockCard.hidden = false;
        setStatus("checking", "Session PIN required");
      }
      if (res.status === 410 && body && body.code === "download_limit_reached") {
        showAwarenessBanner(body.error || "Download limit reached for this session.");
      }
      if (res.status >= 200 && res.status < 300) return body;
      var msg = body && body.error ? body.error
        : "Request failed (" + res.status + ")";
      var err = new Error(msg);
      err.status = res.status;
      err.code = body && body.code ? body.code : "";
      err.silent = res.status === 401; // session UI already switching over
      throw err;
    });
  }

  function api(path, opts) {
    if (token == null) {
      var denied = new Error("no session token");
      denied.silent = true;
      return Promise.reject(denied);
    }
    var o = opts || {};
    var headers = o.headers || {};
    headers["Authorization"] = "Bearer " + token;
    headers["Accept"] = "application/json";
    if (remoteTunnel && remoteTunnel.connected) {
      return remoteTunnel.tunnelFetch(path, {
        method: o.method || "GET",
        headers: headers,
        body: o.body
      }).then(handleApiResponse);
    }
    return fetch(path, {
      method: o.method || "GET",
      headers: headers,
      body: o.body,
      cache: "no-store"
    }).then(handleApiResponse).catch(function (err) {
      if (err && err.status) throw err;
      if (remoteConfig && remoteConfig.signalingUrl) {
        return activateRemoteFallback().then(function () {
          return remoteTunnel.tunnelFetch(path, {
            method: o.method || "GET",
            headers: headers,
            body: o.body
          }).then(handleApiResponse);
        });
      }
      throw err;
    });
  }

  // ------------------------------------------------------------------
  // Real-time Server-Sent Events (Bearer-authenticated via fetch stream)
  // ------------------------------------------------------------------
  var sseState = {
    active: false,
    connecting: false,
    wasEverConnected: false,
    controller: null,
    reconnectTimer: null,
    failures: 0,
    lastEventId: 0
  };

  function disconnectEvents() {
    if (sseState.reconnectTimer) {
      clearTimeout(sseState.reconnectTimer);
      sseState.reconnectTimer = null;
    }
    if (sseState.controller) {
      try { sseState.controller.abort(); } catch (e) { /* gone */ }
      sseState.controller = null;
    }
    sseState.active = false;
    sseState.connecting = false;
  }

  function scheduleEventReconnect(immediate) {
    if (appState.ended || !token) return;
    if (sseState.reconnectTimer) return;
    var delay = immediate ? 120 : retryBackoffMs(Math.max(1, sseState.failures));
    sseState.reconnectTimer = setTimeout(function () {
      sseState.reconnectTimer = null;
      connectEvents();
    }, delay);
  }

  function reconcileAfterEventStream() {
    if (appState.ended || !token) return;
    reconcileActiveTransfers();
    fetchTextMessages();
  }

  function dispatchSSEBlock(rawBlock) {
    if (!rawBlock) return;
    var lines = rawBlock.split(/\r?\n/);
    var eventType = "message";
    var eventId = 0;
    var dataLines = [];
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i];
      if (!line || line.charAt(0) === ":") continue;
      var colon = line.indexOf(":");
      var field = colon >= 0 ? line.slice(0, colon) : line;
      var val = colon >= 0 ? line.slice(colon + 1) : "";
      if (val.charAt(0) === " ") val = val.slice(1);
      if (field === "event") eventType = val;
      else if (field === "id") {
        var parsedId = parseInt(val, 10);
        if (!isNaN(parsedId) && parsedId > 0) eventId = parsedId;
      } else if (field === "data") {
        dataLines.push(val);
      }
    }
    if (dataLines.length === 0) return;

    if (eventId > 0) {
      if (eventId <= sseState.lastEventId) return;
      sseState.lastEventId = eventId;
    }

    var parsed = null;
    try {
      parsed = JSON.parse(dataLines.join("\n"));
    } catch (e) {
      return;
    }

    var envType = (parsed && parsed.type) ? parsed.type : eventType;
    var payload = (parsed && parsed.payload !== undefined) ? parsed.payload : parsed;

    if (envType === "ready") {
      var reconnected = sseState.wasEverConnected || sseState.failures > 0;
      sseState.wasEverConnected = true;
      sseState.active = true;
      sseState.failures = 0;
      setReconnecting(false, "events");
      if (textPollTimer) {
        clearInterval(textPollTimer);
        textPollTimer = null;
      }
      if (reconnected) {
        reconcileAfterEventStream();
      }
      return;
    }

    if (envType === "resync") {
      reconcileAfterEventStream();
      return;
    }

    if (envType === "reconnect") {
      return;
    }

    if (envType === "session.ended") {
      endUnauthorized((payload && payload.code) || "session_ended");
      return;
    }

    if (envType === "files.updated") {
      refreshFiles();
      return;
    }

    if (envType === "text.message" || envType === "text.cleared") {
      fetchTextMessages();
      return;
    }

    if (envType === "clipboard.updated" && payload && payload.content) {
      applyIncomingClipboardItem(payload);
      return;
    }

    if (envType === "clipboard.state") {
      refreshClipboardSyncStatus();
      return;
    }

    if (envType === "batch.pending" || envType === "batch.updated") {
      if (activeBatch && !appState.ended && (!payload || !payload.id || payload.id === activeBatch.id)) {
        if (activeBatch.timer) {
          clearTimeout(activeBatch.timer);
          activeBatch.timer = null;
        }
        pollBatch();
      }
      return;
    }

    if (envType === "download.updated" || envType === "download.progress") {
      if (payload && payload.id && activeDownloadPolls[payload.id]) {
        try { activeDownloadPolls[payload.id](); } catch (e) {}
      }
      return;
    }

    if (envType === "device.ping_alert") {
      handleIncomingPingAlert(payload);
    }
  }

  function connectEvents() {
    if (appState.ended || !token || sseState.active || sseState.connecting) return;
    if (typeof fetch !== "function" || typeof ReadableStream === "undefined" || typeof TextDecoder === "undefined") {
      return;
    }
    if (sseState.reconnectTimer) {
      clearTimeout(sseState.reconnectTimer);
      sseState.reconnectTimer = null;
    }

    var controller = typeof AbortController === "function" ? new AbortController() : null;
    sseState.controller = controller;
    sseState.connecting = true;

    fetch("/api/events", {
      method: "GET",
      headers: {
        "Authorization": "Bearer " + token,
        "Accept": "text/event-stream"
      },
      cache: "no-store",
      signal: controller ? controller.signal : undefined
    }).then(function (res) {
      if (res.status === 401) {
        return readBody(res).then(function (body) {
          sseState.connecting = false;
          endUnauthorized(body && body.code);
        });
      }
      if (res.status === 403) {
        return readBody(res).then(function (body) {
          sseState.connecting = false;
          if (body && body.code === "pin_required") {
            if (flowEl) flowEl.hidden = true;
            if (pinUnlockCard) pinUnlockCard.hidden = false;
            setStatus("checking", "Session PIN required");
            return;
          }
          throw new Error("event stream status " + res.status);
        });
      }
      if (!res.ok || !res.body || typeof res.body.getReader !== "function") {
        throw new Error("event stream status " + res.status);
      }

      sseState.connecting = false;
      var reader = res.body.getReader();
      var decoder = new TextDecoder("utf-8");
      var buffer = "";
      var sawReconnectDirective = false;

      function readLoop() {
        return reader.read().then(function (step) {
          if (appState.ended || sseState.controller !== controller) {
            try { reader.cancel(); } catch (e) {}
            return;
          }
          if (step.done) {
            sseState.active = false;
            sseState.controller = null;
            if (!appState.ended) {
              scheduleTextPoll();
              scheduleEventReconnect(sawReconnectDirective);
            }
            return;
          }
          buffer += decoder.decode(step.value, { stream: true });
          var match;
          while ((match = /\r?\n\r?\n/.exec(buffer)) !== null) {
            var block = buffer.slice(0, match.index);
            buffer = buffer.slice(match.index + match[0].length);
            if (block.indexOf("event: reconnect") >= 0) {
              sawReconnectDirective = true;
            }
            dispatchSSEBlock(block);
          }
          return readLoop();
        });
      }

      return readLoop();
    }).catch(function (err) {
      if (sseState.controller === controller) {
        sseState.controller = null;
      }
      sseState.connecting = false;
      sseState.active = false;
      if (appState.ended || (err && err.name === "AbortError")) return;
      sseState.failures += 1;
      if (sseState.failures >= 2) {
        setReconnecting(true, "events");
      }
      scheduleTextPoll();
      scheduleEventReconnect(false);
    });
  }

  // ------------------------------------------------------------------
  // Upload queue
  //
  // Job phases: queued → declaring → waiting (pending approval) → sending
  // → done; or failed / canceled at any point. Everything from declare to
  // content PUT is sequential: the desktop approves one file at a time.
  // ------------------------------------------------------------------
  function phaseText(job) {
    switch (job.phase) {
      case "queued": return "Queued";
      case "declaring": return "Contacting the desktop…";
      case "waiting": return "Waiting for approval on the desktop…";
      case "sending": return "Uploading…";
      case "resuming": return "Resuming upload…";
      case "reconnecting": {
        var recText = job.reconnectAttempt && job.reconnectMax
          ? "Reconnecting — attempt " + job.reconnectAttempt + "/" + job.reconnectMax
          : "Reconnecting…";
        if (job.err) recText += " · " + job.err;
        return recText;
      }
      case "interrupted": return "Interrupted — ready to resume";
      case "paused": return "Paused";
      case "verifying": return "Verifying…";
      case "canceling": return "Canceling…";
      case "skipped": return "Skipped (Already on desktop)";
      case "done":
        if (job.resolution === "replaced") return "Completed (Replaced)";
        if (job.resolution === "renamed") return "Completed (Renamed)";
        return "Completed";
      case "canceled": return "Canceled";
      case "discarded": return "Discarded";
      case "failed": return "Failed";
      case "retrying": return "Resuming…";
    }
    return job.phase;
  }

  function paint(job) {
    var li = job.el;
    if (!li) return;
    li.dataset.phase = job.phase;
    var r = job.refs;
    var text = phaseText(job);
    var active = job.phase === "sending" || job.phase === "resuming" ||
                 job.phase === "reconnecting" ||
                 job.phase === "interrupted" || job.phase === "paused" ||
                 job.phase === "verifying" || job.phase === "done" ||
                 (job.phase === "canceling" && job.uploaded > 0);
    r.bar.hidden = !active;
    var renderedPercent = job.size > 0
      ? Math.min(100, Math.max(0, Math.round((job.uploaded / job.size) * 100)))
      : (job.phase === "done" ? 100 : 0);
    if (job.phase === "done") renderedPercent = 100;
    r.fill.style.width = renderedPercent + "%";
    var ariaStep = job.phase === "done" ? 100 : Math.floor(renderedPercent / 20) * 20;
    if (r.bar.getAttribute("aria-valuenow") !== String(ariaStep)) {
      r.bar.setAttribute("aria-valuenow", String(ariaStep));
    }
    if ((job.phase === "sending" || job.phase === "resuming" || job.phase === "interrupted" || job.phase === "paused") &&
        job.uploaded > 0 && job.size > 0) {
      text += " " + renderedPercent + "%";
      if ((job.phase === "sending" || job.phase === "resuming") && job.speed > 0) {
        text += " · " + fmtBytes(job.speed) + "/s";
        if (job.eta != null && job.eta > 0) {
          text += " · ETA " + fmtEta(job.eta);
        }
      }
    }
    r.state.textContent = text;
    r.err.hidden = !job.err;
    if (job.err) r.err.textContent = job.err;
    // Terminal jobs release their File object cleanly. Interrupted / paused /
    // retryable jobs keep the File reference so Resume can slice from Upload-Offset.
    if (job.file && (job.phase === "done" || job.phase === "skipped" || job.phase === "canceled" || job.phase === "discarded" ||
                     (job.phase === "failed" && !job.retryable))) {
      job.file = null;
      revokeJobThumb(job);
    }
    // Button is state-dependent.
    var label, action;
    if (job.phase === "sending" || job.phase === "resuming" || job.phase === "reconnecting" ||
        job.phase === "queued" || job.phase === "declaring" || job.phase === "waiting" || job.phase === "verifying") {
      label = "Cancel"; action = function () { requestCancel(job); };
    } else if (job.phase === "canceling") {
      label = "Canceling…"; action = function () { /* in flight */ };
    } else if (job.phase === "done" || job.phase === "skipped" || job.phase === "discarded") {
      label = "Dismiss"; action = function () { removeJob(job); };
    } else if (job.phase === "interrupted" || job.phase === "paused" || job.resumable) {
      label = "Resume";
      action = function () { retryJob(job); };
    } else {
      label = job.retryable ? "Retry" : "Dismiss";
      action = job.retryable
        ? function () { retryJob(job); }
        : function () { removeJob(job); };
    }
    r.btn.textContent = label;
    r.btn.disabled = job.phase === "canceling";
    if (job.btnAction) r.btn.removeEventListener("click", job.btnAction);
    job.btnAction = action;
    r.btn.addEventListener("click", action);
  }

  function buildItem(job) {
    var li = el("li", "queue-item");
    var top = el("div", "queue-item__top");
    var headLeft = el("div", "queue-item__head-left");
    var mediaInfo = classifyMediaName(job.name);
    if (mediaInfo.category === "image" && job.file && typeof URL !== "undefined" && typeof URL.createObjectURL === "function") {
      try {
        job.thumbUrl = URL.createObjectURL(job.file);
        var thumbImg = document.createElement("img");
        thumbImg.className = "queue-thumb";
        thumbImg.alt = "";
        thumbImg.src = job.thumbUrl;
        thumbImg.onerror = function () { thumbImg.hidden = true; revokeJobThumb(job); };
        headLeft.appendChild(thumbImg);
      } catch (e) {}
    }
    headLeft.appendChild(el("span", "queue-item__name", job.name));
    top.appendChild(headLeft);
    top.appendChild(el("span", "queue-item__size", fmtBytes(job.size)));
    var row = el("div", "queue-item__row");
    var state = el("span", "queue-item__state");
    var bar = el("div", "queue-item__bar");
    bar.setAttribute("role", "progressbar");
    bar.setAttribute("aria-valuemin", "0");
    bar.setAttribute("aria-valuemax", "100");
    bar.setAttribute("aria-valuenow", "0");
    var fill = el("i", "queue-item__fill");
    bar.appendChild(fill);
    bar.hidden = true;
    var btn = el("button", "queue-item__btn");
    btn.type = "button";
    var errLine = el("p", "queue-item__err");
    errLine.hidden = true;
    row.appendChild(state);
    row.appendChild(bar);
    row.appendChild(btn);
    li.appendChild(top);
    li.appendChild(row);
    li.appendChild(errLine);
    job.el = li;
    job.refs = { state: state, bar: bar, fill: fill, btn: btn, err: errLine };
    paint(job);
    return li;
  }

  function queuePreparedFiles(filesArr, folder) {
    filesArr.forEach(function (f) {
      var job = {
        // name/size are cached here: paint, buildItem and the manifest
        // read the cache, so a job never has to dereference its File
        // object again. File objects are the only large references a
        // job holds and can then be released at the terminal phase.
        file: f, name: f.name, size: f.size,
        lastModifiedMs: typeof f.lastModified === "number" && f.lastModified > 0 ? Math.round(f.lastModified) : 0,
        id: null, phase: "queued", uploaded: 0,
        failures: 0, autoRetries: 0, reconnectAttempt: 0, reconnectMax: MAX_AUTO_RETRIES,
        retryable: false, err: null,
        xhr: null, timer: null, removed: false, cancelRequested: false,
        cancelInFlight: false,
        el: null, refs: null, btnAction: null, batchID: null, itemID: null,
        relativePath: folder ? f.webkitRelativePath.slice(folder.length + 1) : "",
        rootName: folder || "", group: folder ? "folder:" + folder : "files"
      };
      queue.push(job);
      queueEl.appendChild(buildItem(job));
      if (firefoxLargeUploadWarning(job.size)) {
        setStatus("warning", "Firefox may pause during very large uploads. Keep this page visible; Chrome or Chromium is a temporary alternative if it stalls.");
      }
    });
    syncWakeLock();
    pump();
  }

  function addFiles(fileList, folder) {
    var rawFiles = Array.prototype.slice.call(fileList || []);
    var preset = mediaPresetSelect ? mediaPresetSelect.value : "original";
    if (!folder && preset && preset !== "original" && typeof window.FlitnixMediaOptimize !== "undefined") {
      window.FlitnixMediaOptimize.prepareFiles(rawFiles, preset).then(function (res) {
        if (res.convertedCount > 0 && res.savedBytes > 0) {
          showAwarenessBanner("Media optimized (" + res.convertedCount + " image(s) converted to JPEG, saved " + formatBytes(res.savedBytes) + "; EXIF removed; originals untouched).");
        } else if (res.notes && res.notes.length > 0) {
          showAwarenessBanner(res.notes[0]);
        }
        queuePreparedFiles(res.files, folder);
      });
      return;
    }
    queuePreparedFiles(rawFiles, folder);
  }

  function teardownJobs() {
    disconnectEvents();
    if (textPollTimer) { clearInterval(textPollTimer); textPollTimer = null; }
    releaseWakeLock();
    revokeSharedThumbUrls();
    closeMobilePreview();
    queue.forEach(function (job) {
      job.removed = true;
      revokeJobThumb(job);
      if (job.timer) { clearTimeout(job.timer); job.timer = null; }
      if (job.xhr) { job.cancelRequested = true; try { job.xhr.abort(); } catch (e) { /* gone */ } }
    });
  }

  function removeJob(job) {
    job.removed = true;
    revokeJobThumb(job);
    if (job.timer) { clearTimeout(job.timer); job.timer = null; }
    if (job.xhr) { job.cancelRequested = true; try { job.xhr.abort(); } catch (e) { /* gone */ } }
    var i = queue.indexOf(job);
    if (i >= 0) queue.splice(i, 1);
    if (job.el && job.el.parentNode) job.el.parentNode.removeChild(job.el);
    syncWakeLock();
    // If the removed job was the blocker, let the queue advance.
    if (!pumpBusy && !appState.ended) pump();
  }

  function requestCancel(job) {
    if (job.removed || appState.ended) return;
    if (job.phase === "queued") {
      // Nothing was declared to the desktop yet, so there is nothing to
      // withdraw: removing the row is already the whole cancellation.
      removeJob(job);
      return;
    }
    if (job.phase === "declaring") {
      // The batch POST is in flight and this job has no IDs yet. The intent
      // is carried to the response handler, which withdraws the declared
      // item instead of uploading it.
      job.cancelRequested = true;
      job.phase = "canceling";
      paint(job);
      return;
    }
    if (job.phase === "waiting" || job.phase === "sending" || job.phase === "resuming" || job.phase === "reconnecting") {
      job.cancelRequested = true;
      job.phase = "canceling";
      if (job.timer) { clearTimeout(job.timer); job.timer = null; }
      if (job.xhr) {
        try { job.xhr.abort(); } catch (e) { /* gone */ }
      }
      setReconnecting(false, "upload");
      paint(job);
      cancelDeclaredItem(job, 1);
      return;
    }
    // done / canceled / failed rows expose Retry or Dismiss instead.
  }

  // cancelDeclaredItem asks the desktop to withdraw one already declared
  // item. The response (or an authoritative refresh after a refusal) is the
  // only thing allowed to turn the row into "canceled": a cancel is never
  // shown as done from local intent alone.
  function cancelDeclaredItem(job, attempt) {
    if (job.removed || appState.ended) return;
    // A retry that lost its purpose (the snapshot already settled the row)
    // must not send another request.
    if (job.phase !== "canceling") return;
    if (!job.batchID || !job.itemID) { refreshBatchAfterCancel(); return; }
    job.cancelInFlight = true;
    api("/api/batches/" + encodeURIComponent(job.batchID) +
        "/items/" + encodeURIComponent(job.itemID), { method: "DELETE" })
      .then(function (batch) {
        job.cancelInFlight = false;
        if (job.removed || appState.ended) return;
        applyBatchSnapshot(batch);
        if (activeBatch) watchBatch();
        else pump();
      })
      .catch(function (err) {
        job.cancelInFlight = false;
        if (job.removed || appState.ended || (err && err.silent)) return;
        if (err && (err.status === 404 || err.status === 409)) {
          // 409 means the item moved past cancellation (completed, failed or
          // the batch ended); 404 means the desktop no longer owns it. Either
          // way the authoritative snapshot decides what to show.
          refreshBatchAfterCancel();
          return;
        }
        if (attempt < CANCEL_RETRIES) {
          setReconnecting(true, "batch");
          waitThen(job, backoffMs(attempt), function () {
            cancelDeclaredItem(job, attempt + 1);
          });
          return;
        }
        refreshBatchAfterCancel();
      });
  }

  function refreshBatchAfterCancel() {
    if (!activeBatch || appState.ended) return;
    api("/api/batches/" + encodeURIComponent(activeBatch.id)).then(function (batch) {
      if (!activeBatch || appState.ended) return;
      applyBatchSnapshot(batch);
      if (activeBatch) watchBatch();
      else pump();
    }).catch(function (err) {
      if (!activeBatch || appState.ended || (err && err.silent)) return;
      if (err && err.status === 404) {
        // The desktop no longer knows the batch. Nothing can be confirmed,
        // so the row says so instead of pretending it was canceled.
        activeBatch.jobs.forEach(function (other) {
          if (other.removed || other.phase === "done" || other.phase === "canceled") return;
          other.phase = "failed";
          other.err = "The desktop no longer has this transfer. Retry to send it again.";
          other.retryable = true;
          other.cancelRequested = false;
          paint(other);
        });
        activeBatch = null; pumpBusy = false; pump();
        return;
      }
      // Still unreachable: keep the row in "canceling" and let the regular
      // batch poll establish the truth when the connection returns.
      activeBatch.failures += 1;
      setReconnecting(true, "batch");
      var batch = activeBatch;
      waitThen(batch, backoffMs(batch.failures), pollBatch);
    });
  }


  function cancelJob(job, msg) {
    if (job.removed || appState.ended) return;
    job.xhr = null;
    job.phase = "canceled";
    job.err = msg || null;
    paint(job);
    pumpBusy = false;
    pump();
  }

  function failJob(job, msg, retryable) {
    if (job.removed || appState.ended) { pumpBusy = false; return; }
    job.xhr = null;
    job.phase = "failed";
    job.err = msg || "Failed";
    job.retryable = !!retryable;
    paint(job);
    pumpBusy = false;
    pump();
  }

  function doneJob(job) {
    if (job.removed || appState.ended) { pumpBusy = false; return; }
    job.xhr = null;
    job.timer = null;
    job.phase = "done";
    job.err = null;
    paint(job);
    pumpBusy = false;
    pump();
  }

  function retryJob(job) {
    if (appState.ended || !job.file) return;
    job.err = null;
    job.failures = 0;
    job.autoRetries = 0;
    job.reconnectAttempt = 0;
    job.speed = 0;
    job.eta = 0;
    job.retryable = false;
    job.cancelRequested = false;
    job.cancelInFlight = false;
    if (job.batchID && job.itemID && job.resumable) {
      // Resume existing approved batch item directly from authoritative server Upload-Offset
      job.phase = "resuming";
      paint(job);
      syncWakeLock();
      pumpBusy = true;
      var resumeSiblings = queue.filter(function (q) {
        return !q.removed && q.batchID === job.batchID;
      });
      activeBatch = { id: job.batchID, jobs: resumeSiblings.length ? resumeSiblings : [job], failures: 0, timer: null };
      sendBatchItem(job);
      return;
    }
    job.id = null;
    job.batchID = null;
    job.itemID = null;
    job.resumable = false;
    job.phase = "retrying";
    job.uploaded = 0;
    if (job.refs && job.refs.fill) job.refs.fill.style.width = "0%";
    if (job.refs && job.refs.bar) job.refs.bar.hidden = true;
    paint(job);
    syncWakeLock();
    // Fresh restart when no durable server batch remains
    setTimeout(function () {
      if (job.removed || appState.ended) return;
      job.phase = "queued";
      paint(job);
      pump();
    }, 200);
  }

  function pump() {
    if (pumpBusy || appState.ended) return;
    var first = queue.find(function (job) { return job.phase === "queued"; });
    if (!first) return;
    var jobs = queue.filter(function (job) {
      return job.phase === "queued" && job.group === first.group;
    });
    if (!jobs.length) return;
    pumpBusy = true;
    jobs.forEach(function (job) { job.phase = "declaring"; paint(job); });
    fetchSessionInfo().then(function (hints) {
      var needHash = hints && (hints.conflictPolicy === "skip_identical" || hints.conflictPolicy === "ask");
      if (!needHash) return Promise.resolve();
      return Promise.all(jobs.map(function (job) {
        if (job.sha256 || !job.file || job.removed || job.cancelRequested) return Promise.resolve();
        return computeFileSHA256Hex(job.file).then(function (h) {
          if (h) job.sha256 = h;
        });
      }));
    }).then(function () {
      return api("/api/batches", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          direction: "phone_to_desktop",
          kind: jobs[0].rootName ? "folder" : "files",
          rootName: jobs[0].rootName || undefined,
          items: jobs.map(function (job) {
            return {
              relativePath: jobs[0].rootName ? job.relativePath : job.name,
              size: job.size,
              lastModifiedMs: job.lastModifiedMs || undefined,
              sha256: job.sha256 || undefined
            };
          })
        })
      });
    }).then(function (batch) {
      if (appState.ended) { pumpBusy = false; return; }
      if (!batch || !batch.id || !Array.isArray(batch.items) ||
          batch.items.length !== jobs.length) {
        throw new Error("The desktop gave an unexpected batch reply");
      }
      activeBatch = { id: batch.id, jobs: jobs, failures: 0, timer: null };
      syncWakeLock();
      var cancels = [];
      batch.items.forEach(function (item, index) {
        var job = jobs[index];
        if (job.removed) return;
        job.batchID = batch.id;
        job.itemID = item.id;
        if (item.resolution) job.resolution = item.resolution;
        if (item.state === "skipped") {
          job.phase = "skipped";
          job.resolution = "skipped";
          paint(job);
        } else if (job.cancelRequested) {
          // Withdrawn while the declaration was in flight: now that the item
          // has an ID, withdraw it on the desktop instead of uploading it.
          job.phase = "canceling";
          paint(job);
          cancels.push(job);
        } else {
          job.phase = "waiting";
          paint(job);
        }
      });
      pumpBusy = false;
      cancels.forEach(function (job) { cancelDeclaredItem(job, 1); });
      var thumbBudget = 8;
      jobs.forEach(function (job) {
        if (!job.removed && !job.cancelRequested && job.phase !== "skipped" && thumbBudget > 0 && classifyMediaName(job.name).category === "image") {
          thumbBudget--;
          generateAndUploadThumb(job);
        }
      });
      if (batch.state === "completed") {
        activeBatch = null; syncWakeLock(); pump(); return;
      }
      watchBatch();
    }).catch(function (err) {
      jobs.forEach(function (job) {
        if (job.removed) return;
        if (job.cancelRequested) {
          // The declaration itself failed, so nothing exists on the desktop:
          // a local cancellation is accurate and needs no server call.
          job.phase = "canceled";
          job.err = "Canceled before it was sent.";
          job.cancelRequested = false;
          paint(job);
          return;
        }
        job.phase = "failed";
        if (err && err.status === 507) {
          job.err = "Desktop storage is low. Free up disk space before sending these files.";
        } else {
          job.err = (!err || !err.status || err.status >= 500)
            ? "Could not reach the desktop. Check the Wi-Fi connection and retry."
            : (err.message || "The desktop refuses this batch.");
        }
        job.retryable = true;
        paint(job);
      });
      pumpBusy = false;
      syncWakeLock();
    });
  }

  function watchBatch() {
    if (!activeBatch || appState.ended) return;
    activeBatch.timer = setTimeout(pollBatch, sseState.active ? SSE_BACKUP_POLL_MS : POLL_MS);
  }

  // applyBatchSnapshot folds one authoritative BatchView into the local job
  // rows. Only the desktop decides that a file is done, failed or canceled;
  // local intent never does. A row stays "canceling" while its DELETE is in
  // flight, and after an unconfirmed cancel it falls back to the real queue
  // state instead of claiming a cancellation that never happened.
  function applyBatchSnapshot(batch) {
    if (!activeBatch || !batch || !Array.isArray(batch.items)) return;
    batch.items.forEach(function (item) {
      var job = null;
      if (item.id) {
        for (var j = 0; j < activeBatch.jobs.length; j++) {
          if (activeBatch.jobs[j] && activeBatch.jobs[j].itemID === item.id) {
            job = activeBatch.jobs[j];
            break;
          }
        }
      }
      if (!job) job = activeBatch.jobs[item.sequence];
      if (!job || job.removed) return;
      var changed = false;
      if (typeof item.transferred === "number" && item.transferred !== job.uploaded) {
        job.uploaded = item.transferred;
        changed = true;
      }
      var phase = job.phase;
      var err = job.err;
      var retryable = job.retryable;
      // A cancel is still progressing while its DELETE is in flight or a
      // retry is scheduled. A snapshot from that window must not silently
      // abandon the intent: the row stays "canceling" until the request is
      // answered or the retries are exhausted.
      var cancelPending = job.phase === "canceling" && (job.cancelInFlight || !!job.timer);
      var decided = true;
      switch (item.state) {
        case "completed":
          phase = "done"; err = null; retryable = false; job.resumable = false;
          if (item.resolution) job.resolution = item.resolution;
          break;
        case "skipped":
          phase = "skipped"; err = null; retryable = false; job.resumable = false; job.resolution = "skipped";
          break;
        case "canceled":
          phase = "canceled"; err = "Upload canceled."; retryable = false; job.resumable = false; break;
        case "discarded":
          phase = "discarded"; err = "Partial upload discarded."; retryable = false; job.resumable = false; break;
        case "rejected":
          phase = "failed"; err = "The desktop declined this file."; retryable = false; job.resumable = false; break;
        case "failed":
          phase = "failed"; err = item.error || "Transfer failed."; retryable = true; job.resumable = false; break;
      case "interrupted":
        decided = false;
        if (!cancelPending && job.phase !== "resuming" && job.phase !== "sending" && job.phase !== "reconnecting") {
          phase = "interrupted";
          err = item.error || "Interrupted — ready to resume.";
          retryable = true;
          job.resumable = true;
        }
        break;
        case "paused":
          decided = false;
          if (!cancelPending) {
            phase = "paused";
            err = "Paused on desktop.";
            retryable = true;
            job.resumable = true;
          }
          break;
        case "transferring":
          decided = false;
          if (!cancelPending) {
            if (job.phase === "canceling") {
              job.cancelRequested = false;
              err = "Cancellation was not confirmed; the file is still transferring.";
            }
            if (job.phase !== "resuming") phase = "sending";
          }
          break;
        default: // pending / approved / queued: not started yet
          decided = false;
          if (!cancelPending && job.phase === "canceling") {
            job.cancelRequested = false;
            phase = "waiting";
            err = "Cancellation was not confirmed; the file is still queued.";
          }
      }
      if (decided) job.cancelRequested = false;
      if (phase !== job.phase || err !== job.err) changed = true;
      job.phase = phase;
      job.err = err;
      job.retryable = retryable;
      if (changed) paint(job);
    });
  }

  function pollBatch() {
    if (!activeBatch || appState.ended) return;
    api("/api/batches/" + encodeURIComponent(activeBatch.id)).then(function (batch) {
      if (!activeBatch || appState.ended) return;
      activeBatch.failures = 0;
      setReconnecting(false, "batch");
      applyBatchSnapshot(batch);
      if (!activeBatch) return;
      if (batch.state === "paused") {
        activeBatch.jobs.forEach(function (job) {
          if (job.phase === "waiting") job.phase = "queued";
          paint(job);
        });
        activeBatch = null; pumpBusy = false; syncWakeLock(); pump(); return;
      }
      if (batch.approvalState === "rejected" || batch.state === "rejected") {
        activeBatch = null; pumpBusy = false; syncWakeLock(); pump(); return;
      }
      // Allow adaptive concurrency across waiting items: up to 3–4 small files (<10 MiB)
      // in Auto mode, <=2 medium files (<100 MiB), sequential for large files (>=100 MiB).
      if (batch.approvalState === "approved" || batch.state === "queued" || batch.state === "interrupted" || batch.state === "transferring") {
        dispatchWaitingJobs(batch);
        return;
      }
      watchBatch();
    }).catch(function (err) {
      if (!activeBatch || appState.ended || (err && err.silent)) return;
      if (err && err.status === 404) {
        // The desktop genuinely no longer knows this batch.
        activeBatch.jobs.forEach(function (job) {
          if (job.removed || job.phase === "done" || job.phase === "canceled") return;
          job.phase = "failed"; job.err = "The desktop no longer has this transfer. Retry to send it again."; job.retryable = true;
          job.cancelRequested = false;
          paint(job);
        });
        activeBatch = null; pumpBusy = false;
        syncWakeLock();
        return;
      }
      // Anything else (network drop, timeout, 5xx) is transient. Keep the
      // session and the queue, show that we are reconnecting, and retry with
      // a bounded backoff. A real session end arrives as a 401 above.
      activeBatch.failures += 1;
      setReconnecting(true, "batch");
      var batch = activeBatch;
      waitThen(batch, backoffMs(batch.failures), pollBatch);
    });
  }

  function retryBackoffMs(attempt) {
    var base = Math.min(RETRY_MAX_MS, RETRY_BASE_MS * Math.pow(2, Math.max(0, attempt - 1)));
    var jitter = 0.8 + 0.4 * Math.random();
    return Math.round(base * jitter);
  }

  // Server-requested delay via the Retry-After header (delta seconds or HTTP
  // date); 0 when absent/invalid. Parsing lives in upload-client.js so the
  // worker and page share one policy.
  function retryAfterMsOf(e) {
    if (!e || typeof e.retryAfterMs !== "number" || e.retryAfterMs <= 0) return 0;
    return e.retryAfterMs;
  }

  function formatRetryAfterMs(ms) {
    if (ms >= 60000) return Math.round(ms / 1000 / 60) + " min";
    return Math.round(ms / 100) / 10 + " s";
  }

  function scheduleAutoRetry(job, e) {
    var isOffline = (typeof navigator !== "undefined" && navigator.onLine === false);
    // While Wi-Fi/hotspot is completely offline, park the job without burning
    // retry attempts so it auto-resumes the instant connectivity returns.
    if (isOffline && job.file) {
      job.phase = "reconnecting";
      job.resumable = true;
      job.retryable = true;
      job.err = "Waiting for Wi-Fi / hotspot to reconnect — saved bytes preserved.";
      setReconnecting(true, "upload");
      paint(job);
      waitThen(job, 15000, function () {
        if (job.removed || appState.ended || job.cancelRequested || !activeBatch) {
          setReconnecting(false, "upload");
          return;
        }
        fetch("/ping", { cache: "no-store" }).then(function (pingRes) {
          if (job.removed || appState.ended || job.cancelRequested) return;
          if (!pingRes.ok) throw new Error("ping failed");
          setReconnecting(false, "upload");
          job.err = null;
          job.phase = "resuming";
          paint(job);
          sendBatchItem(job);
        }).catch(function () {
          if (job.removed || appState.ended || job.cancelRequested) return;
          scheduleAutoRetry(job, e);
        });
      });
      return;
    }

    job.autoRetries = (job.autoRetries || 0) + 1;
    if (job.autoRetries > MAX_AUTO_RETRIES || !job.file) {
      setReconnecting(false, "upload");
      job.phase = "interrupted";
      job.err = (e && e.message) || "Upload interrupted — tap Resume to continue.";
      job.retryable = true;
      job.resumable = true;
      paint(job);
      pumpBusy = false;
      syncWakeLock();
      return;
    }
    job.phase = "reconnecting";
    job.reconnectAttempt = job.autoRetries;
    job.reconnectMax = MAX_AUTO_RETRIES;
    job.resumable = true;
    job.retryable = true;
    job.err = null;
    setReconnecting(true, "upload");
    paint(job);

    // Honor any server-requested Retry-After: the wait is the longer of the
    // jittered backoff and the server request. Past MAX_AUTO_RETRY_WAIT_MS the
    // item stays deferred (manual retry via the Resume button) instead of
    // retrying earlier than the server asked.
    var delay = retryBackoffMs(job.autoRetries);
    var ra = retryAfterMsOf(e);
    if (ra > delay) delay = ra;
    if (delay > MAX_AUTO_RETRY_WAIT_MS) {
      job.err = "Server asked to retry after " + formatRetryAfterMs(delay) +
        " — tap Resume when ready.";
      paint(job);
      setReconnecting(false, "upload");
      return;
    }

    waitThen(job, delay, function () {
      if (job.removed || appState.ended || job.cancelRequested || !activeBatch) {
        setReconnecting(false, "upload");
        return;
      }
      fetch("/ping", { cache: "no-store" }).then(function (pingRes) {
        if (job.removed || appState.ended || job.cancelRequested) return;
        if (!pingRes.ok) throw new Error("ping failed");
        setReconnecting(false, "upload");
        job.phase = "resuming";
        paint(job);
        sendBatchItem(job);
      }).catch(function () {
        if (job.removed || appState.ended || job.cancelRequested) return;
        scheduleAutoRetry(job, e);
      });
    });
  }

  function effectiveStreamBudget(activeJobs, candidateJob) {
    var cap = Math.max(1, Math.min(4, Number(sessionHints && sessionHints.concurrency) || 4));
    var mode = (sessionHints && sessionHints.concurrencyMode) || "auto";
    if (mode === "manual") return cap;
    if (candidateJob && candidateJob.size >= LARGE_FILE_THRESHOLD) return 1;
    for (var i = 0; i < activeJobs.length; i++) {
      if (activeJobs[i].size >= LARGE_FILE_THRESHOLD) return 1;
    }
    var hasMedium = candidateJob && candidateJob.size >= SMALL_FILE_THRESHOLD;
    if (!hasMedium) {
      for (var j = 0; j < activeJobs.length; j++) {
        if (activeJobs[j].size >= SMALL_FILE_THRESHOLD) { hasMedium = true; break; }
      }
    }
    return hasMedium ? Math.min(cap, 2) : Math.min(cap, 3);
  }

  function dispatchWaitingJobs(batchSnapshot) {
    if (!activeBatch || appState.ended) return;
    syncQueuePauseBtn();
    if (appState.queuePaused) {
      watchBatch();
      return;
    }
    var activeJobs = [];
    var nonTerminal = 0;
    var waitingJobs = [];
    var blockingCount = 0;
    for (var i = 0; i < activeBatch.jobs.length; i++) {
      var job = activeBatch.jobs[i];
      if (job.removed || job.phase === "done" || job.phase === "skipped" ||
          job.phase === "canceled" || job.phase === "discarded" || job.phase === "failed") continue;
      nonTerminal++;
      if (job.phase === "sending" || job.phase === "resuming" || job.phase === "reconnecting") {
        activeJobs.push(job);
      } else if (job.phase === "canceling" || job.phase === "interrupted") {
        blockingCount++;
      } else if (job.phase === "waiting") {
        waitingJobs.push(job);
      }
    }
    if (nonTerminal === 0) {
      activeBatch = null; pumpBusy = false; syncQueuePauseBtn(); syncWakeLock(); pump(); return;
    }
    if (waitingJobs.length === 0) {
      watchBatch();
      return;
    }
    var dispatchedAny = false;
    var useParallel = waitingJobs.length > 1 || activeJobs.length > 0;
    for (var w = 0; w < waitingJobs.length; w++) {
      var cand = waitingJobs[w];
      var limit = effectiveStreamBudget(activeJobs, cand);
      if (activeJobs.length >= limit) break;
      cand.phase = cand.uploaded > 0 ? "resuming" : "sending";
      cand.useParallel = useParallel && limit > 1;
      activeJobs.push(cand);
      paint(cand);
      sendBatchItem(cand);
      dispatchedAny = true;
    }
    if (!dispatchedAny && blockingCount > 0 && activeJobs.length === 0) {
      watchBatch();
    }
  }

  function sendBatchItem(job) {
    putBatchContent(job).then(function () {
      if (job.phase === "done" || job.phase === "canceled" || job.phase === "discarded") return;
      setReconnecting(false, "upload");
      job.autoRetries = 0;
      job.phase = "done"; job.err = null; job.resumable = false; paint(job);
      if (activeBatch) {
        var stillPending = false;
        activeBatch.jobs.forEach(function (other) {
          if (other !== job && other.phase === "queued") other.phase = "waiting";
          if (!other.removed && other.phase !== "done" && other.phase !== "skipped" &&
              other.phase !== "canceled" && other.phase !== "discarded" && other.phase !== "failed") {
            stillPending = true;
          }
          if (other !== job) paint(other);
        });
        if (stillPending) {
          dispatchWaitingJobs(null);
          return;
        }
      }
      watchBatch();
    }).catch(function (e) {
      if (!activeBatch || job.removed || appState.ended) return;
      if (job.phase === "done" || job.phase === "canceled" || job.phase === "discarded") return;
      if (job.cancelRequested) {
        setReconnecting(false, "upload");
        job.phase = "canceling"; job.err = null; job.retryable = false;
        paint(job);
        if (activeBatch) watchBatch();
        return;
      }
      if (e && e.aborted) {
        setReconnecting(false, "upload");
        job.phase = "canceled"; job.err = "Upload canceled."; job.resumable = false;
        job.batchID = null; job.itemID = null; job.uploaded = 0;
        activeBatch.jobs.forEach(function (other) {
          if (other !== job && other.phase === "waiting") other.phase = "queued";
          if (other !== job) paint(other);
        });
        paint(job);
        activeBatch = null; pumpBusy = false;
        syncWakeLock();
        return;
      }
      if (e && e.resumable) {
        if (typeof e.offset === "number" && e.offset >= 0 && e.offset <= job.size) {
          job.uploaded = e.offset;
        }
        if (e.transient) {
          scheduleAutoRetry(job, e);
          return;
        }
        setReconnecting(false, "upload");
        job.phase = e.paused ? "paused" : "interrupted";
        job.err = (e && e.message) || "Upload interrupted — tap Resume to continue.";
        job.retryable = true;
        job.resumable = true;
        paint(job);
        pumpBusy = false;
        syncWakeLock();
        return;
      }
      job.phase = "failed";
      job.err = (e && e.message) || "Upload failed.";
      job.retryable = true;
      job.resumable = false;
      job.batchID = null;
      job.itemID = null;
      job.uploaded = 0;
      activeBatch.jobs.forEach(function (other) {
        if (other !== job && other.phase === "waiting") other.phase = "queued";
        if (other !== job) paint(other);
      });
      paint(job);
      activeBatch = null; pumpBusy = false;
      syncWakeLock();
    });
  }

  function errorCode(res) {
    try { var parsed = JSON.parse(res.responseText); return parsed && parsed.code; } catch (e) { return undefined; }
  }

  function putBatchContent(job) {
    var lastPaint = 0;
    var lastLoaded = job.uploaded || 0;
    var lastTime = Date.now();
    var currentSpeed = 0;

    var putHeaders = {
      "Authorization": "Bearer " + token,
      "X-Flitnix-Compact-Ack": "1"
    };
    if (job.useParallel) {
      putHeaders["X-Flitnix-Stream"] = "parallel";
    }
    var stream = FlitnixUpload.streamResumable({
      url: "/api/batches/" + encodeURIComponent(job.batchID) +
        "/items/" + encodeURIComponent(job.itemID) + "/content",
      headers: putHeaders,
      skipInitialHead: job.uploaded === 0 && job.phase !== "resuming",
      file: job.file,
      onProgress: function (loaded, total) {
        job.uploaded = Math.min(job.size, loaded);
        var now = Date.now();
        var dt = (now - lastTime) / 1000;
        if (dt >= 0.25 && loaded >= lastLoaded) {
          var instant = (loaded - lastLoaded) / dt;
          currentSpeed = currentSpeed === 0 ? instant : (0.7 * currentSpeed + 0.3 * instant);
          job.speed = currentSpeed;
          lastLoaded = loaded;
          lastTime = now;
          if (currentSpeed > 0 && job.size > job.uploaded) {
            job.eta = Math.round((job.size - job.uploaded) / currentSpeed);
          }
        }
        if (loaded > 0 && job.phase === "resuming") job.phase = "sending";
        if (now - lastPaint >= PAINT_MIN_MS || loaded === total) { lastPaint = now; paint(job); }
      }
    });
    job.xhr = { abort: stream.abort };

    return stream.promise.then(function (res) {
      job.xhr = null;
      if (job.removed || appState.ended) throw { aborted: true };
      if (res.status === 401) { endUnauthorized(errorCode(res)); throw { aborted: true }; }
      if (res.status >= 200 && res.status < 300) {
        try {
          var okBody = JSON.parse(res.responseText);
          if (okBody && okBody.resolution) job.resolution = okBody.resolution;
        } catch (ignore) {}
        diagnoseUpload("completed", job);
        return;
      }
      var code = errorCode(res);
      if (res.status === 507) {
        var lowErr = new Error("Desktop storage is low. Free up disk space before resuming.");
        lowErr.status = 507;
        lowErr.resumable = true;
        lowErr.offset = typeof res.offset === "number" ? res.offset : job.uploaded;
        lowErr.retryAfterMs = retryAfterMsOf(res);
        throw lowErr;
      }
      if (code === "paused") {
        var pauseErr = new Error("Upload paused on desktop.");
        pauseErr.resumable = true;
        pauseErr.paused = true;
        pauseErr.offset = typeof res.offset === "number" ? res.offset : job.uploaded;
        throw pauseErr;
      }
      if (code === "queue_busy") {
        var busyErr = new Error("Desktop is busy with other transfers — waiting to continue.");
        busyErr.resumable = true;
        busyErr.transient = true;
        busyErr.offset = typeof res.offset === "number" ? res.offset : job.uploaded;
        busyErr.retryAfterMs = 1000;
        throw busyErr;
      }
      if (code === "chunk_interrupted" || code === "stall" ||
          (res.status === 409 && code === "offset_mismatch") ||
          res.status === 408 || res.status === 429 ||
          res.status === 502 || res.status === 503 || res.status === 504) {
        var srvOffset = typeof res.offset === "number" ? res.offset : job.uploaded;
        if (res.status === 409 && code === "offset_mismatch") {
          try {
            var mmBody = JSON.parse(res.responseText);
            if (mmBody && typeof mmBody.expectedOffset === "number" && mmBody.expectedOffset >= 0 && mmBody.expectedOffset <= job.size) {
              srvOffset = mmBody.expectedOffset;
            }
          } catch (ignoreMm) {}
        }
        var intErr = new Error("Upload interrupted — reconnecting to continue from saved bytes.");
        intErr.resumable = true;
        intErr.transient = true;
        intErr.offset = srvOffset;
        intErr.retryAfterMs = retryAfterMsOf(res);
        throw intErr;
      }
      var msg = "Upload failed (" + res.status + ")";
      try { var parsed = JSON.parse(res.responseText); if (parsed && parsed.error) msg = parsed.error; } catch (e) {}
      throw new Error(msg);
    }, function (err) {
      job.xhr = null;
      if (err && err.aborted) {
        diagnoseUpload(job.cancelRequested ? "canceled" : "aborted", job);
        throw { aborted: true };
      }
      var off = (err && typeof err.offset === "number") ? err.offset : job.uploaded;
      if (err && err.timeout) {
        diagnoseUpload("timeout", job);
        var tErr = new Error("Upload timed out. Saved bytes are preserved — reconnecting.");
        tErr.resumable = true;
        tErr.transient = true;
        tErr.offset = off;
        throw tErr;
      }
      diagnoseUpload("network-error", job);
      var nErr = new Error("Network error while uploading. Saved bytes are preserved — reconnecting.");
      nErr.resumable = true;
      nErr.transient = true;
      nErr.offset = off;
      throw nErr;
    });
  }

  // ------------------------------------------------------------------
  // Shared files (desktop → phone)
  // ------------------------------------------------------------------
  function refreshFiles() {
    var generation = ++filesRefreshGeneration;
    refreshBtn.disabled = true;
    var prev = refreshBtn.textContent;
    refreshBtn.textContent = "Loading…";
    api("/api/sources").then(function (data) {
      if (appState.ended || generation !== filesRefreshGeneration) return;
      var list = Array.isArray(data) ? data : [];
      if (browseState.source) {
        var stillShared = list.filter(function (s) { return s && s.id === browseState.source.id; })[0];
        if (stillShared) {
          browseState.source = stillShared;
          return loadFolderPage(stillShared, browseState.prefix, 0, false);
        }
        resetBrowseState();
      }
      drawFiles(list);
    }).catch(function (err) {
      if (appState.ended || (err && err.silent)) return;
      if (generation === filesRefreshGeneration) {
        resetBrowseState();
        drawFiles([]);
        filesEmptyEl.textContent = err.message || "Could not load the desktop files.";
      }
    }).then(function () {
      if (generation === filesRefreshGeneration) {
        refreshBtn.disabled = false;
        refreshBtn.textContent = prev;
      }
    });
  }

  function resetBrowseState() {
    browseState.source = null;
    browseState.prefix = "";
    browseState.items = [];
    browseState.totalEntries = 0;
    browseState.hasMore = false;
    browseState.nextCursor = null;
    browseState.selected = {};
    browseState.itemNames = {};
    if (folderNavEl) {
      folderNavEl.hidden = true;
      folderNavEl.textContent = "";
    }
  }

  function classifySearchFilterCategory(name) {
    var info = classifyMediaName(name);
    if (info.category === "image") return "image";
    if (info.category === "video") return "video";
    if (info.category === "pdf" || info.category === "text") return "document";
    var dot = String(name || "").lastIndexOf(".");
    var ext = dot >= 0 ? String(name).slice(dot + 1).toLowerCase() : "";
    if (ext === "md" || ext === "csv" || ext === "json" || ext === "doc" || ext === "docx" ||
        ext === "xls" || ext === "xlsx" || ext === "ppt" || ext === "pptx" || ext === "rtf" ||
        ext === "odt" || ext === "ods" || ext === "odp" || ext === "log") {
      return "document";
    }
    return "other";
  }

  function matchesSharedFilter(f) {
    if (filesSearchQuery) {
      if (String(f.name || "").toLowerCase().indexOf(filesSearchQuery) === -1) {
        return false;
      }
    }
    if (filesFilterCategory !== "all") {
      if (f.kind === "folder") return false;
      return classifySearchFilterCategory(f.name) === filesFilterCategory;
    }
    return true;
  }

  function renderFilteredFiles() {
    revokeSharedThumbUrls();
    if (folderNavEl) {
      folderNavEl.hidden = true;
      folderNavEl.textContent = "";
    }
    filesEl.textContent = "";
    var allItems = cachedSharedSources;
    if (filesToolbarEl) filesToolbarEl.hidden = allItems.length === 0;
    var items = allItems.filter(matchesSharedFilter);
    filesEmptyEl.hidden = items.length > 0;
    var actions = document.getElementById("file-actions");
    if (actions) actions.hidden = items.length === 0;
    downloadSelectedBtn.hidden = items.length === 0;
    downloadSelectedBtn.disabled = items.length === 0;
    if (!allItems.length) {
      filesEmptyEl.textContent = tr("mobile.filesEmpty", "Nothing is shared with this session yet.");
      return;
    }
    if (!items.length) {
      filesEmptyEl.textContent = tr("mobile.filesNoMatch", "No matching shared files.");
      return;
    }
    items.forEach(function (f) {
      filesEl.appendChild(fileRow(f));
    });
    updateDownloadSelection();
  }

  if (filesSearchInput) {
    filesSearchInput.addEventListener("input", function () {
      filesSearchQuery = String(filesSearchInput.value || "").trim().toLowerCase();
      if (!browseState.source) {
        renderFilteredFiles();
      }
    });
  }

  if (filesFilterPills) {
    filesFilterPills.addEventListener("click", function (ev) {
      var btn = ev.target && ev.target.closest ? ev.target.closest("[data-filter]") : null;
      if (!btn) return;
      filesFilterCategory = btn.getAttribute("data-filter") || "all";
      var buttons = filesFilterPills.querySelectorAll("[data-filter]");
      for (var i = 0; i < buttons.length; i++) {
        buttons[i].setAttribute("aria-pressed", buttons[i] === btn ? "true" : "false");
      }
      if (!browseState.source) {
        renderFilteredFiles();
      }
    });
  }

  function drawFiles(list) {
    cachedSharedSources = (Array.isArray(list) ? list : []).filter(function (f) {
      return f && f.id && f.name && (f.kind === "file" || f.kind === "folder");
    });
    renderFilteredFiles();
  }

  function fileRow(f) {
    var li = el("li", "file-item");
    var left = el("div", "file-item__meta");
    left.appendChild(el("span", "file-item__name", f.name));
    left.appendChild(el("span", "file-item__size", f.kind === "folder"
      ? (f.itemCount + " items · " + fmtBytes(f.totalBytes))
      : fmtBytes(f.totalBytes)));
    var check = document.createElement("input");
    check.type = "checkbox";
    check.className = "source-check";
    check.value = f.id;
    check.setAttribute("aria-label", "Select " + f.name);
    check.addEventListener("change", updateDownloadSelection);
    li.appendChild(check);
    var mediaInfo = f.kind === "folder" ? { category: "folder", thumbSupported: false, previewSupported: false, ext: "DIR" } : classifyMediaName(f.name);
    var thumbWrap = el("div", "file-thumb-wrap");
    var badge = el("span", "file-ext-badge", mediaInfo.ext);
    thumbWrap.appendChild(badge);
    if (mediaInfo.thumbSupported) {
      var thumbImg = document.createElement("img");
      thumbImg.className = "file-thumb-img";
      thumbImg.alt = "";
      thumbImg.hidden = true;
      thumbWrap.appendChild(thumbImg);
      loadAuthenticatedThumb(thumbImg, "/api/files/" + encodeURIComponent(f.id) + "/thumb", badge);
    }
    li.appendChild(thumbWrap);
    li.appendChild(left);
    var actions = el("div", "file-item__actions");
    if (f.kind !== "folder" && mediaInfo.previewSupported) {
      var prevBtn = el("button", "btn btn--small btn--ghost", "Preview");
      prevBtn.type = "button";
      prevBtn.setAttribute("aria-label", "Preview " + f.name);
      prevBtn.addEventListener("click", function () {
        openMobilePreview(f.id, null, f.name, f.totalBytes);
      });
      actions.appendChild(prevBtn);
    }
    if (f.kind === "folder") {
      var browseBtn = el("button", "btn btn--small btn--ghost", "Browse");
      browseBtn.type = "button";
      browseBtn.setAttribute("aria-label", "Browse folder " + f.name);
      browseBtn.addEventListener("click", function () {
        resetBrowseState();
        browseState.source = f;
        loadFolderPage(f, "", 0, false);
      });
      actions.appendChild(browseBtn);
    }
    var btn = el("button", "btn btn--small");
    btn.type = "button";
    btn.textContent = "Download";
    btn.addEventListener("click", function () { downloadSources([f], btn); });
    actions.appendChild(btn);
    li.appendChild(actions);
    return li;
  }

  function loadFolderPage(source, prefix, cursor, append) {
    var url = "/api/sources/" + encodeURIComponent(source.id) + "/items?prefix=" + encodeURIComponent(prefix || "") +
      "&cursor=" + encodeURIComponent(String(cursor || 0)) + "&limit=200";
    return api(url).then(function (page) {
      if (appState.ended) return;
      browseState.source = source;
      browseState.prefix = page.prefix || "";
      browseState.totalEntries = page.totalEntries || 0;
      browseState.hasMore = Boolean(page.hasMore);
      browseState.nextCursor = typeof page.nextCursor === "number" ? page.nextCursor : null;
      var newItems = Array.isArray(page.items) ? page.items : [];
      browseState.items = append ? browseState.items.concat(newItems) : newItems;
      newItems.forEach(function (entry) {
        if (entry && entry.id) {
          browseState.itemNames[entry.id] = entry.name;
        }
      });
      renderFolderView();
    }).catch(function (err) {
      if (appState.ended || (err && err.silent)) return;
      filesEmptyEl.hidden = false;
      filesEmptyEl.textContent = (err && err.message) || "Could not open folder.";
    });
  }

  function renderFolderBreadcrumbs() {
    if (!folderNavEl || !browseState.source) return;
    folderNavEl.hidden = false;
    folderNavEl.textContent = "";

    var backBtn = el("button", "btn btn--small btn--ghost", "← All shared");
    backBtn.type = "button";
    backBtn.addEventListener("click", function () {
      resetBrowseState();
      refreshFiles();
    });
    folderNavEl.appendChild(backBtn);

    var crumbs = el("nav", "breadcrumbs");
    crumbs.setAttribute("aria-label", "Folder path");

    function addCrumb(label, targetPrefix, isCurrent) {
      var b = el("button", "breadcrumb-btn", label);
      b.type = "button";
      if (isCurrent) {
        b.setAttribute("aria-current", "location");
        b.disabled = true;
      } else {
        b.addEventListener("click", function () {
          loadFolderPage(browseState.source, targetPrefix, 0, false);
        });
      }
      crumbs.appendChild(b);
    }

    var segs = browseState.prefix ? browseState.prefix.split("/").filter(Boolean) : [];
    addCrumb(browseState.source.name, "", segs.length === 0);
    var acc = "";
    segs.forEach(function (seg, idx) {
      acc = acc ? (acc + "/" + seg) : seg;
      crumbs.appendChild(el("span", "breadcrumb-sep", "/"));
      var target = acc;
      addCrumb(seg, target, idx === segs.length - 1);
    });
    folderNavEl.appendChild(crumbs);
  }

  function renderFolderView() {
    revokeSharedThumbUrls();
    renderFolderBreadcrumbs();
    filesEl.textContent = "";
    // Top-level search/filter apply to shared sources only. Hide them inside
    // a browsed folder so visible controls always do something.
    if (filesToolbarEl) filesToolbarEl.hidden = true;
    var entries = browseState.items || [];
    filesEmptyEl.hidden = entries.length > 0;
    if (!entries.length) {
      filesEmptyEl.textContent = "This folder is empty.";
    }
    var actions = document.getElementById("file-actions");
    if (actions) actions.hidden = false;
    downloadSelectedBtn.hidden = false;

    entries.forEach(function (entry) {
      filesEl.appendChild(browseEntryRow(entry));
    });

    if (browseState.hasMore && browseState.nextCursor !== null) {
      var moreLi = el("li", "");
      var moreBtn = el("button", "btn btn--small btn--ghost browse-load-more",
        "Load more (" + entries.length + " / " + browseState.totalEntries + ")");
      moreBtn.type = "button";
      moreBtn.addEventListener("click", function () {
        moreBtn.disabled = true;
        moreBtn.textContent = "Loading…";
        loadFolderPage(browseState.source, browseState.prefix, browseState.nextCursor, true);
      });
      moreLi.appendChild(moreBtn);
      filesEl.appendChild(moreLi);
    }
    updateDownloadSelection();
  }

  function browseEntryRow(entry) {
    var li = el("li", "file-item");
    var left = el("div", "file-item__meta");
    if (entry.kind === "dir") {
      left.appendChild(el("span", "file-item__name", "📁 " + entry.name + "/"));
      left.appendChild(el("span", "file-item__size",
        (entry.itemCount || 0) + " items · " + fmtBytes(entry.totalBytes || 0)));
      li.appendChild(left);
      var openBtn = el("button", "btn btn--small btn--ghost", "Open");
      openBtn.type = "button";
      openBtn.setAttribute("aria-label", "Open folder " + entry.name);
      openBtn.addEventListener("click", function () {
        loadFolderPage(browseState.source, entry.path, 0, false);
      });
      li.appendChild(openBtn);
      return li;
    }

    var check = document.createElement("input");
    check.type = "checkbox";
    check.className = "source-check browse-item-check";
    check.value = entry.id;
    check.checked = Boolean(browseState.selected[entry.id]);
    check.setAttribute("aria-label", "Select " + entry.name);
    check.addEventListener("change", function () {
      if (check.checked) {
        browseState.selected[entry.id] = true;
      } else {
        delete browseState.selected[entry.id];
      }
      updateDownloadSelection();
    });
    li.appendChild(check);

    var entryInfo = classifyMediaName(entry.name);
    var eThumbWrap = el("div", "file-thumb-wrap");
    var eBadge = el("span", "file-ext-badge", entryInfo.ext);
    eThumbWrap.appendChild(eBadge);
    if (entryInfo.thumbSupported && browseState.source) {
      var eThumbImg = document.createElement("img");
      eThumbImg.className = "file-thumb-img";
      eThumbImg.alt = "";
      eThumbImg.hidden = true;
      eThumbWrap.appendChild(eThumbImg);
      loadAuthenticatedThumb(eThumbImg, "/api/files/" + encodeURIComponent(browseState.source.id) + "/thumb?itemId=" + encodeURIComponent(entry.id), eBadge);
    }
    li.appendChild(eThumbWrap);

    left.appendChild(el("span", "file-item__name", entry.name));
    left.appendChild(el("span", "file-item__size", fmtBytes(entry.size || 0)));
    li.appendChild(left);

    var entryActions = el("div", "file-item__actions");
    if (entryInfo.previewSupported && browseState.source) {
      var ePrevBtn = el("button", "btn btn--small btn--ghost", "Preview");
      ePrevBtn.type = "button";
      ePrevBtn.addEventListener("click", function () {
        openMobilePreview(browseState.source.id, entry.id, entry.name, entry.size || 0);
      });
      entryActions.appendChild(ePrevBtn);
    }
    var dlBtn = el("button", "btn btn--small", "Download");
    dlBtn.type = "button";
    dlBtn.addEventListener("click", function () {
      downloadSelectedFolderItems(browseState.source, [entry.id], [{ id: entry.id, name: entry.name }], dlBtn);
    });
    entryActions.appendChild(dlBtn);
    li.appendChild(entryActions);
    return li;
  }

  var downloadIntegrityEl = document.getElementById("download-integrity");

  function renderDownloadIntegrityCard(grant, sources, btn) {
    if (!downloadIntegrityEl) return null;
    downloadIntegrityEl.hidden = false;
    downloadIntegrityEl.innerHTML = "";

    var header = el("div", "download-integrity__header");
    var title = el("h3", "download-integrity__title", grant.filename || "Downloaded file");
    var badge = el("span", "download-integrity__badge badge--downloading", "Downloading");
    header.appendChild(title);
    header.appendChild(badge);
    downloadIntegrityEl.appendChild(header);

    var msg = el("p", "download-integrity__msg", "Downloading file from desktop…");
    downloadIntegrityEl.appendChild(msg);

    var hashbox = el("div", "download-integrity__hashbox");
    var code = el("code", "", "Expected SHA-256: " + (grant.sha256 ? grant.sha256 : "Calculating…"));
    hashbox.appendChild(code);
    var copyBtn = null;
    function addCopyBtn(digest) {
      if (copyBtn) return;
      copyBtn = el("button", "btn btn--small btn--ghost", "Copy");
      copyBtn.type = "button";
      copyBtn.addEventListener("click", function () {
        copyToClipboard(digest, function () {
          copyBtn.textContent = "Copied!";
          setTimeout(function () { copyBtn.textContent = "Copy"; }, 2000);
        });
      });
      hashbox.appendChild(copyBtn);
    }
    if (grant.sha256) {
      addCopyBtn(grant.sha256);
    }
    downloadIntegrityEl.appendChild(hashbox);

    var actions = el("div", "download-integrity__actions");
    downloadIntegrityEl.appendChild(actions);

    return {
      setBadge: function (text, className) {
        badge.textContent = text;
        badge.className = "download-integrity__badge " + className;
      },
      setMessage: function (text) {
        msg.textContent = text;
      },
      setDigest: function (digest) {
        code.textContent = "Expected SHA-256: " + digest;
        addCopyBtn(digest);
      },
      setActions: function (nodes) {
        actions.innerHTML = "";
        nodes.forEach(function (n) { actions.appendChild(n); });
      }
    };
  }

  function verifyPickedFile(file, expectedHex, card, sources, btn) {
    if (!expectedHex) {
      card.setBadge("Verification unavailable", "badge--unavailable");
      card.setMessage("No expected checksum was provided by the server.");
      return;
    }
    var hasher = (typeof sha256 !== "undefined" && sha256.create) ? sha256.create() : null;
    if (!hasher) {
      card.setBadge("Verification unavailable in this browser", "badge--unavailable");
      card.setMessage("Incremental cryptographic hashing is not available in this browser.");
      return;
    }

    card.setBadge("Verifying…", "badge--verifying");
    card.setMessage("Reading and hashing \"" + file.name + "\" in bounded 64 KB chunks… (0%)");
    card.setActions([]);

    var totalSize = file.size;
    var processed = 0;
    var lastUpdate = 0;

    function finishHash() {
      var actualDigest = hasher.hex().toLowerCase();
      var wantDigest = expectedHex.toLowerCase();
      if (actualDigest === wantDigest) {
        card.setBadge("Verified", "badge--verified");
        card.setMessage("Verified — Exact SHA-256 match! Received bytes are identical to source (" + actualDigest.slice(0, 16) + "…).");
      } else {
        card.setBadge("Verification failed", "badge--failed");
        card.setMessage("Verification failed — Checksum mismatch! Actual: " + actualDigest.slice(0, 16) + "…, Expected: " + wantDigest.slice(0, 16) + "…");
        var retry = el("button", "btn btn--small", "Retry Download");
        retry.type = "button";
        retry.addEventListener("click", function () {
          if (card && card.retry) card.retry(); else downloadSources(sources, btn);
        });
        card.setActions([retry]);
      }
    }

    if (typeof file.stream === "function") {
      var reader = file.stream().getReader();
      function readChunk() {
        reader.read().then(function (result) {
          if (result.done) {
            finishHash();
            return;
          }
          hasher.update(result.value);
          processed += result.value.length;
          var now = Date.now();
          if (now - lastUpdate > 150) {
            lastUpdate = now;
            var pct = totalSize > 0 ? Math.min(100, Math.round((processed / totalSize) * 100)) : 100;
            card.setMessage("Reading and hashing \"" + file.name + "\" in bounded 64 KB chunks… (" + pct + "%)");
          }
          readChunk();
        }).catch(function (err) {
          card.setBadge("Verification failed", "badge--failed");
          card.setMessage("Error reading file stream: " + (err && err.message ? err.message : err));
        });
      }
      readChunk();
    } else {
      var chunkSize = 64 * 1024;
      var offset = 0;
      function readSlice() {
        if (offset >= totalSize) {
          finishHash();
          return;
        }
        var slice = file.slice(offset, offset + chunkSize);
        var fr = new FileReader();
        fr.onload = function (e) {
          hasher.update(new Uint8Array(e.target.result));
          offset += chunkSize;
          processed = Math.min(totalSize, offset);
          var now = Date.now();
          if (now - lastUpdate > 150) {
            lastUpdate = now;
            var pct = totalSize > 0 ? Math.min(100, Math.round((processed / totalSize) * 100)) : 100;
            card.setMessage("Reading and hashing \"" + file.name + "\" in bounded 64 KB chunks… (" + pct + "%)");
          }
          readSlice();
        };
        fr.onerror = function () {
          card.setBadge("Verification failed", "badge--failed");
          card.setMessage("File read error during checksum verification.");
        };
        fr.readAsArrayBuffer(slice);
      }
      readSlice();
    }
  }

  function downloadSources(sources, btn) {
    return runDownloadGrant({ sourceIds: sources.map(function (source) { return source.id; }) }, sources, btn);
  }

  function downloadSelectedFolderItems(source, itemIds, displaySources, btn) {
    return runDownloadGrant({ sourceId: source.id, itemIds: itemIds }, displaySources, btn);
  }

  function runDownloadGrant(grantBody, sources, btn) {
    btn.disabled = true;
    var prev = btn.textContent;
    btn.textContent = "Preparing…";
    fetch("/api/download-grants", {
      method: "POST",
      headers: { "Authorization": "Bearer " + token, "Content-Type": "application/json" },
      body: JSON.stringify(grantBody),
      cache: "no-store"
    }).then(function (res) {
      if (res.status === 401) {
        return res.json().catch(function () { return null; }).then(function (body) {
          endUnauthorized(body && body.code);
          throw new Error("silent");
        });
      }
      if (!res.ok) {
        return res.text().then(function (t) {
          var msg = "Download failed (" + res.status + ")";
          try {
            var parsed = JSON.parse(t);
            if (parsed && parsed.error) msg = parsed.error;
          } catch (e) { /* plain body */ }
          throw new Error(msg);
        });
      }
      return res.json().then(function (grant) {
        if (!grant || !grant.downloadUrl) throw new Error("The desktop returned an invalid download grant.");
        var dlKey = grant.progressId || grant.downloadUrl;
        activeDownloads[dlKey] = true;
        syncWakeLock();
        var card = renderDownloadIntegrityCard(grant, sources, btn);
        if (card) {
          card.retry = function () { runDownloadGrant(grantBody, sources, btn); };
        }

        // Check if browser supports showSaveFilePicker in secure context
        if (typeof window.showSaveFilePicker === "function") {
          var streamingStarted = false;
          window.showSaveFilePicker({ suggestedName: grant.filename }).then(function (handle) {
            if (card) {
              card.setBadge("Downloading", "badge--downloading");
              card.setMessage("Streaming to storage and hashing incrementally…");
            }
            return handle.createWritable().then(function (writable) {
              streamingStarted = true;
              var MAX_DL_RETRIES = 10;
              var MAX_TOTAL_DL_RETRIES = 32;
              var RESET_RETRIES_AFTER_BYTES = 4 * 1024 * 1024;
              var received = 0;
              var totalSize = null;
              var validatorETag = "";
              var acceptRanges = true;
              var retries = 0;
              var totalRetries = 0;
              var bytesSinceRetry = 0;
              var dlCanceled = false;
              var dlRetryHolder = { timer: null };
              var streamHasher = (typeof sha256 !== "undefined" && sha256.create) ? sha256.create() : null;

              function isStrongETag(tag) {
                return Boolean(tag && tag.indexOf("W/") !== 0 && tag.indexOf("w/") !== 0);
              }

              function parseContentRange(cr) {
                if (!cr) return null;
                var m = String(cr).match(/^bytes\s+(\d+)-(\d+)\/(\d+|\*)$/i);
                if (!m) return null;
                return {
                  start: parseInt(m[1], 10),
                  end: parseInt(m[2], 10),
                  total: m[3] === "*" ? null : parseInt(m[3], 10)
                };
              }

              function finishAndVerify() {
                return writable.close().then(function () {
                  delete activeDownloads[dlKey];
                  syncWakeLock();
                  if (card) card.setBadge("Verifying…", "badge--verifying");
                  var checkDigest = grant.sha256;
                  function verifyStream() {
                    if (streamHasher && checkDigest) {
                      var actualHex = streamHasher.hex().toLowerCase();
                      if (actualHex === checkDigest.toLowerCase()) {
                        if (card) {
                          card.setBadge("Verified", "badge--verified");
                          card.setMessage("Verified — Exact SHA-256 match! Saved directly to disk (" + actualHex.slice(0, 16) + "…).");
                        }
                      } else if (card) {
                        card.setBadge("Verification failed", "badge--failed");
                        card.setMessage("Verification failed — Streamed checksum mismatch!");
                        var retry = el("button", "btn btn--small", "Retry Download");
                        retry.type = "button";
                        retry.addEventListener("click", function () {
                          if (card && card.retry) card.retry(); else downloadSources(sources, btn);
                        });
                        card.setActions([retry]);
                      }
                    } else if (card) {
                      card.setBadge("Downloaded", "badge--waiting");
                      card.setMessage("File saved directly to disk.");
                    }
                  }
                  if (!checkDigest && grant.progressId) {
                    api("/api/download-progress/" + encodeURIComponent(grant.progressId)).then(function (p) {
                      if (p && p.sha256) checkDigest = p.sha256;
                      if (card && card.setDigest && checkDigest) card.setDigest(checkDigest);
                      verifyStream();
                    }).catch(verifyStream);
                  } else {
                    verifyStream();
                  }
                });
              }

              function showPausedResumeActions(errMsg) {
                if (!card) return;
                card.setBadge("Paused", "badge--waiting");
                var where = received > 0 ? ("at " + fmtBytes(received) + (totalSize ? " / " + fmtBytes(totalSize) : "")) : "before starting";
                card.setMessage("Download paused " + where + " (" + errMsg + "). Tap Resume to continue without losing progress.");
                var resumeBtn = el("button", "btn btn--small", "Resume Download");
                resumeBtn.type = "button";
                resumeBtn.addEventListener("click", function () {
                  if (dlCanceled) return;
                  retries = 0;
                  card.setBadge("Resuming…", "badge--downloading");
                  card.setMessage("Resuming from " + fmtBytes(received) + "…");
                  card.setActions([]);
                  fetchAttempt().catch(onStreamStopped);
                });
                var cancelBtn = el("button", "btn btn--small btn--ghost", "Cancel");
                cancelBtn.type = "button";
                cancelBtn.addEventListener("click", function () {
                  dlCanceled = true;
                  if (dlRetryHolder.timer) { clearTimeout(dlRetryHolder.timer); dlRetryHolder.timer = null; }
                  delete activeDownloads[dlKey];
                  syncWakeLock();
                  writable.abort().catch(function () {});
                  card.setBadge("Canceled", "badge--canceled");
                  card.setMessage("Download canceled.");
                  card.setActions([]);
                });
                card.setActions([resumeBtn, cancelBtn]);
              }

              function onStreamStopped(err) {
                if (dlCanceled) return;
                var fatal = err && (err.fatal || err.status === 401 || err.status === 403 || err.status === 404 || err.status === 410);
                // Keep the open writable handle for resumable single-file downloads
                // so the user can resume from `received` instead of restarting from 0.
                if (!fatal && received > 0 && acceptRanges && !grant.archive && !appState.ended) {
                  showPausedResumeActions((err && err.message) || "network dropped");
                  return;
                }
                delete activeDownloads[dlKey];
                syncWakeLock();
                writable.abort().catch(function () {});
                if (card) {
                  card.setBadge("Failed", "badge--failed");
                  card.setMessage("Download interrupted: " + ((err && err.message) || "network error"));
                  var retryBtn = el("button", "btn btn--small", "Retry Download");
                  retryBtn.type = "button";
                  retryBtn.addEventListener("click", function () {
                    if (card && card.retry) card.retry(); else downloadSources(sources, btn);
                  });
                  card.setActions([retryBtn]);
                }
              }

              function scheduleRetry(errMsg, retryAfterMs) {
                var isOffline = (typeof navigator !== "undefined" && navigator.onLine === false);
                var delay;
                if (isOffline) {
                  delay = 15000;
                  if (card) {
                    card.setBadge("Waiting for network…", "badge--waiting");
                    var offHint = (acceptRanges && !grant.archive && received > 0)
                      ? ("saved " + fmtBytes(received))
                      : "waiting to reconnect";
                    card.setMessage("Wi-Fi / hotspot offline (" + offHint + ") — will resume automatically when back online.");
                  }
                } else {
                  retries += 1;
                  totalRetries += 1;
                  bytesSinceRetry = 0;
                  var base = Math.min(15000, 1000 * Math.pow(2, retries - 1));
                  delay = Math.round(base * (0.8 + Math.random() * 0.4));
                  // Honor a server-requested Retry-After (never shorter than the
                  // jittered backoff; the caller rejects waits beyond the cap).
                  if (typeof retryAfterMs === "number" && retryAfterMs > delay) delay = retryAfterMs;
                  if (card) {
                    card.setBadge("Reconnecting…", "badge--waiting");
                    var resumeHint = (acceptRanges && !grant.archive)
                      ? ("resuming from " + fmtBytes(received))
                      : "restarting archive download";
                    card.setMessage("Interrupted (" + errMsg + ") — " + resumeHint + " (attempt " + retries + "/" + MAX_DL_RETRIES + ")…");
                  }
                }
                return new Promise(function (resolve) {
                  waitThen(dlRetryHolder, delay, resolve);
                }).then(function () {
                  if (dlCanceled || appState.ended) throw { fatal: true, message: "canceled" };
                  return fetchAttempt();
                });
              }

              function fetchAttempt() {
                if (dlCanceled) return Promise.reject({ fatal: true, message: "canceled" });
                var headers = {};
                if (received > 0 && acceptRanges && !grant.archive) {
                  headers["Range"] = "bytes=" + received + "-";
                  if (isStrongETag(validatorETag)) {
                    headers["If-Range"] = validatorETag;
                  }
                }
                return fetch(grant.downloadUrl, { headers: headers, cache: "no-store" }).then(function (resp) {
                  if (resp.status === 416 && received > 0 && totalSize !== null && received === totalSize) {
                    return finishAndVerify();
                  }
                  if (!resp.ok) {
                    var httpErr = new Error("HTTP " + resp.status);
                    httpErr.status = resp.status;
                    httpErr.retryAfterMs = window.FlitnixUpload ?
                      FlitnixUpload.parseRetryAfterMs(resp.headers && resp.headers.get("Retry-After"), Date.now()) : 0;
                    throw httpErr;
                  }
                  var arHdr = resp.headers ? String(resp.headers.get("Accept-Ranges") || "").toLowerCase() : "";
                  if (arHdr === "none") acceptRanges = false;
                  var respETag = resp.headers ? resp.headers.get("ETag") : "";
                  if (resp.status === 200) {
                    var cl = resp.headers ? parseInt(resp.headers.get("Content-Length") || "", 10) : NaN;
                    totalSize = isFinite(cl) && cl >= 0 ? cl : null;
                    if (isStrongETag(respETag)) validatorETag = respETag;
                    if (received > 0) {
                      // Server returned a fresh 200 representation (e.g. If-Range mismatch or archive).
                      received = 0;
                      streamHasher = (typeof sha256 !== "undefined" && sha256.create) ? sha256.create() : null;
                      return writable.truncate(0).then(function () {
                        return writable.seek(0);
                      }).then(function () {
                        return consumeBody(resp);
                      });
                    }
                    return consumeBody(resp);
                  }
                  if (resp.status === 206) {
                    var cr = parseContentRange(resp.headers ? resp.headers.get("Content-Range") : "");
                    if (!cr || cr.start !== received) {
                      var mismatchErr = new Error("Unexpected Content-Range offset");
                      mismatchErr.fatal = true;
                      throw mismatchErr;
                    }
                    if (cr.total !== null) totalSize = cr.total;
                    if (!validatorETag && isStrongETag(respETag)) validatorETag = respETag;
                    return consumeBody(resp);
                  }
                  return consumeBody(resp);
                }).catch(function (err) {
                  if (appState.ended || dlCanceled) throw err;
                  var retryAfterMs = err && typeof err.retryAfterMs === "number" ? err.retryAfterMs : 0;
                  var isOffline = (typeof navigator !== "undefined" && navigator.onLine === false);
                  var retryable = !(err && (err.fatal || err.status === 401 || err.status === 403 || err.status === 404 || err.status === 410));
                  if (retryable && (isOffline || (retries < MAX_DL_RETRIES && totalRetries < MAX_TOTAL_DL_RETRIES))) {
                    if (retryAfterMs > MAX_AUTO_RETRY_WAIT_MS) {
                      // Deferred: the server asked for a longer wait than the
                      // automatic policy allows — surface it instead of retrying early.
                      throw new Error("Server requested retry after " + formatRetryAfterMs(retryAfterMs));
                    }
                    return scheduleRetry(err && err.message ? err.message : "network error", retryAfterMs);
                  }
                  throw err;
                });
              }

              function consumeBody(resp) {
                var reader = resp.body.getReader();
                var lastUpdate = 0;
                function pump() {
                  return reader.read().then(function (result) {
                    if (result.done) {
                      if (totalSize !== null && received !== totalSize) {
                        var shortErr = new Error("stream ended early at " + fmtBytes(received) + " / " + fmtBytes(totalSize));
                        if (retries < MAX_DL_RETRIES && totalRetries < MAX_TOTAL_DL_RETRIES) {
                          return scheduleRetry(shortErr.message);
                        }
                        throw shortErr;
                      }
                      return finishAndVerify();
                    }
                    var chunk = result.value;
                    // Commit bytes to disk BEFORE advancing `received` or the
                    // hasher so a failed write can never skip bytes on resume.
                    return writable.write(chunk).then(function () {
                      if (streamHasher) streamHasher.update(chunk);
                      received += chunk.length;
                      bytesSinceRetry += chunk.length;
                      if (bytesSinceRetry >= RESET_RETRIES_AFTER_BYTES) {
                        retries = 0;
                      }
                      var now = Date.now();
                      if (now - lastUpdate > 200) {
                        lastUpdate = now;
                        if (card) {
                          card.setBadge("Downloading", "badge--downloading");
                          card.setMessage("Streaming and hashing incrementally… (" + fmtBytes(received) + (totalSize ? " / " + fmtBytes(totalSize) : "") + ")");
                        }
                      }
                      return pump();
                    });
                  });
                }
                return pump();
              }

              return fetchAttempt().catch(function (err) {
                if (dlCanceled) return;
                var fatal = err && (err.fatal || err.status === 401 || err.status === 403 || err.status === 404 || err.status === 410);
                if (!fatal && received > 0 && acceptRanges && !grant.archive && !appState.ended) {
                  showPausedResumeActions((err && err.message) || "network dropped");
                  return;
                }
                return writable.abort().catch(function () {}).then(function () { throw err; });
              });
            });
          }).catch(function (e) {
            // User cancelled picker or browser refused stream -> fall back to native download
            if (e && e.name === "AbortError") {
              delete activeDownloads[dlKey];
              syncWakeLock();
              if (card) {
                card.setBadge("Canceled", "badge--canceled");
                card.setMessage("Download save prompt was canceled.");
              }
              return;
            }
            if (streamingStarted || (e && (e.status === 401 || e.status === 403 || e.status === 404 || e.status === 410))) {
              delete activeDownloads[dlKey];
              syncWakeLock();
              if (card) {
                card.setBadge("Failed", "badge--failed");
                card.setMessage("Download interrupted: " + ((e && e.message) || "network error"));
                var retryBtn = el("button", "btn btn--small", "Retry Download");
                retryBtn.type = "button";
                retryBtn.addEventListener("click", function () {
                  if (card && card.retry) card.retry(); else downloadSources(sources, btn);
                });
                card.setActions([retryBtn]);
              }
              return;
            }
            // Fall back to native download only when picker/stream could not start
            startNativeDownload(grant.downloadUrl, grant.progressId);
            if (grant.progressId) watchDownloadProgress(grant.progressId, grant, card, sources, btn);
          });
        } else {
          // Native download fallback (mobile browsers / HTTP)
          startNativeDownload(grant.downloadUrl, grant.progressId);
          if (grant.progressId) watchDownloadProgress(grant.progressId, grant, card, sources, btn);
        }
      });
    }).catch(function (err) {
      if (err && err.message === "silent") return;
      var msg = err && err.message ? err.message : "Download failed.";
      if (err instanceof TypeError) {
        msg = "Network error — could not reach the desktop.";
      }
      showDownloadError(sources[0], msg);
    }).then(function () {
      btn.disabled = false;
      btn.textContent = prev;
    });
  }

  // The browser's own download manager fetches the grant URL. It is loaded in
  // an off-screen frame (never display:none, which iOS Safari can ignore), and
  // never by navigating this page: if the server answers with an error instead
  // of an attachment, a top-level navigation would replace this page and
  // discard the session token held only in memory.
  var downloadFrames = {};
  function startNativeDownload(url, progressId) {
    var frame = document.createElement("iframe");
    frame.className = "offscreen-frame";
    frame.setAttribute("aria-hidden", "true");
    frame.tabIndex = -1;
    frame.src = url;
    document.body.appendChild(frame);
    var key = progressId || url;
    downloadFrames[key] = frame;
    // Safety net only; normally the watcher removes it at the terminal state.
    setTimeout(function () { removeDownloadFrame(key); }, 30 * 60 * 1000);
  }
  function removeDownloadFrame(key) {
    var frame = downloadFrames[key];
    if (!frame) return;
    delete downloadFrames[key];
    if (frame.parentNode) frame.parentNode.removeChild(frame);
  }

  function updateDownloadSelection() {
    if (browseState.source) {
      var ids = Object.keys(browseState.selected);
      downloadSelectedBtn.disabled = ids.length === 0;
      downloadSelectedBtn.textContent = ids.length > 0 ? ("Download selected (" + ids.length + ")") : "Download selected";
      return;
    }
    var selected = filesEl.querySelectorAll(".source-check:checked");
    downloadSelectedBtn.disabled = selected.length === 0;
    downloadSelectedBtn.textContent = "Download selected";
  }

  // Follows one archive/file download. It polls only while the download is
  // live and stops at the first terminal answer; a transient failure retries
  // with a bounded backoff instead of abandoning the watch.
  function watchDownloadProgress(id, grant, card, sources, btn) {
    var failures = 0;
    var fallbackOffered = false;
    var startedAt = Date.now();
    activeDownloads[id] = true;
    activeDownloadPolls[id] = tick;
    syncWakeLock();
    function tick() {
      if (appState.ended) return;
      api("/api/download-progress/" + encodeURIComponent(id)).then(function (p) {
        failures = 0;
        setReconnecting(false, "download");
        if (p.state === "pending" && !fallbackOffered && Date.now() - startedAt > 2500 && card && grant && grant.downloadUrl) {
          fallbackOffered = true;
          card.setMessage("Waiting for browser download prompt… If it didn't appear (common on iOS Safari), tap Save File below.");
          var directLink = el("a", "btn btn--small", "Save File");
          directLink.href = grant.downloadUrl;
          if (grant.filename) directLink.setAttribute("download", grant.filename);
          card.setActions([directLink]);
        }
        if (p.state === "failed" || p.state === "expired") {
          delete activeDownloadPolls[id];
          // Give mobile browser download managers a grace window to issue an
          // automatic Range continuation before removing the hidden iframe.
          setTimeout(function () {
            delete activeDownloads[id];
            syncWakeLock();
          }, 10000);
          setTimeout(function () {
            removeDownloadFrame(id);
          }, 60000);
          if (card) {
            card.setBadge("Interrupted", "badge--canceled");
            card.setMessage("Download was interrupted (" + (p.error || "connection lost") + "). " +
              (!grant.archive && grant.downloadUrl
                ? "Tap Resume Download to continue with the same grant, or Download Again to restart."
                : "Tap Download Again to retry."));
            var actions = [];
            if (!grant.archive && grant.downloadUrl && p.state === "failed") {
              var resumeLink = el("a", "btn btn--small", "Resume Download");
              resumeLink.href = grant.downloadUrl;
              if (grant.filename) resumeLink.setAttribute("download", grant.filename);
              actions.push(resumeLink);
            }
            if (sources && btn) {
              var retryBtn = el("button", "btn btn--small" + (actions.length ? " btn--ghost" : ""), "Download Again");
              retryBtn.type = "button";
              retryBtn.addEventListener("click", function () {
                if (card && card.retry) card.retry(); else downloadSources(sources, btn);
              });
              actions.push(retryBtn);
            }
            if (actions.length) card.setActions(actions);
          }
          return;
        }
        if (p.state === "completed") {
          delete activeDownloadPolls[id];
          // Do NOT yank the hidden download iframe or release wake lock the
          // instant the server finishes writing to its TCP send buffer: on
          // mobile browsers removing the iframe cancels a stream that is still
          // draining buffered bytes / committing the ZIP central directory.
          setTimeout(function () {
            delete activeDownloads[id];
            syncWakeLock();
          }, 10000);
          setTimeout(function () {
            removeDownloadFrame(id);
          }, 60000);
          if (card && grant) {
            var finalDigest = (p && p.sha256) || grant.sha256;
            if (finalDigest && card.setDigest) {
              card.setDigest(finalDigest);
            }
            card.setBadge("Checksum available", "badge--waiting");
            card.setMessage("Checksum available; download not automatically verified by native browser. You can verify your saved file below:");
            var verifyLabel = el("label", "btn btn--small", "Verify Downloaded File");
            var fileInput = document.createElement("input");
            fileInput.type = "file";
            fileInput.hidden = true;
            fileInput.addEventListener("change", function () {
              if (fileInput.files && fileInput.files[0]) {
                verifyPickedFile(fileInput.files[0], finalDigest, card, sources, btn);
              }
            });
            verifyLabel.appendChild(fileInput);
            var redownloadBtn = el("button", "btn btn--small btn--ghost", "Download Again");
            redownloadBtn.type = "button";
            redownloadBtn.addEventListener("click", function () {
              if (card && card.retry) card.retry(); else downloadSources(sources, btn);
            });
            card.setActions([verifyLabel, redownloadBtn]);
          }
          return;
        }
        setTimeout(tick, sseState.active ? SSE_PROGRESS_BACKUP_MS : PROGRESS_POLL_MS);
      }).catch(function (err) {
        if (appState.ended || (err && err.silent)) return;
        if (err && err.status === 404) {
          delete activeDownloadPolls[id];
          setTimeout(function () {
            delete activeDownloads[id];
            syncWakeLock();
          }, 10000);
          // Progress records expire 2 minutes after an interruption while the
          // continuation cookie stays valid for 30 minutes: keep Resume usable.
          if (card && grant && !grant.archive && grant.downloadUrl) {
            card.setBadge("Interrupted", "badge--waiting");
            card.setMessage("Status expired while offline — your browser may still resume this download:");
            var contLink = el("a", "btn btn--small", "Resume Download");
            contLink.href = grant.downloadUrl;
            if (grant.filename) contLink.setAttribute("download", grant.filename);
            var freshActions = [contLink];
            if (sources && btn) {
              var freshBtn = el("button", "btn btn--small btn--ghost", "Download Again");
              freshBtn.type = "button";
              freshBtn.addEventListener("click", function () {
                if (card && card.retry) card.retry(); else downloadSources(sources, btn);
              });
              freshActions.push(freshBtn);
            }
            card.setActions(freshActions);
          }
          return;
        }
        failures += 1;
        if (failures >= MAX_PROGRESS_FAILURES) {
          delete activeDownloads[id];
          delete activeDownloadPolls[id];
          syncWakeLock();
          setReconnecting(false, "download");
          return;
        }
        setTimeout(tick, backoffMs(failures));
      });
    }
    setTimeout(tick, sseState.active ? SSE_PROGRESS_BACKUP_MS : PROGRESS_POLL_MS);
  }

  function showDownloadError(f, msg) {
    // Reuse the empty line as an inline error carrier.
    filesEmptyEl.hidden = false;
    filesEmptyEl.textContent = "Saving \"" + f.name + "\": " + msg;
    setTimeout(function () {
      if (!appState.ended) refreshFiles();
    }, 3500);
  }

  function saveBlob(blob, name) {
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    window.setTimeout(function () { URL.revokeObjectURL(url); }, 10000);
  }

  /* Content-Disposition parsing (mime.FormatMediaType output):
   *   attachment; filename="a b.png"            (ASCII names)
   *   attachment; filename*=utf-8''a%20b.png    (non-ASCII names)
   * Percent-decodes RFC 5987 values; falls back to the listed name. */
  function dispositionName(cd, fallback) {
    if (!cd) return fallback;
    var m = cd.match(/filename\*\s*=\s*([^;]+)/i);
    if (m) {
      var starred = m[1].trim();
      var trio = starred.match(/^[^']*'[^']*'(.*)$/);
      var value = trio ? trio[1] : starred;
      try { value = decodeURIComponent(value); } catch (err) { /* raw */ }
      return value || fallback;
    }
    m = cd.match(/filename\s*=\s*("[^"]*"|[^;]+)/i);
    if (m) {
      var plain = m[1].trim();
      if (plain.charAt(0) === "\"") plain = plain.slice(1, -1);
      plain = plain.replace(/\\(.)/g, "$1");
      return plain || fallback;
    }
    return fallback;
  }

  // ------------------------------------------------------------------
  // Quick Text & Link Sharing
  // ------------------------------------------------------------------
  function renderTextMessages(messages) {
    if (!textMessagesEl) return;
    textMessagesEl.innerHTML = "";
    if (!messages || !messages.length) {
      var emptyLi = el("li", "muted", "No messages yet. Send a note or link to get started.");
      emptyLi.style.padding = "0.5rem 0";
      textMessagesEl.appendChild(emptyLi);
      return;
    }
    // Render newest message first so the latest note is visible at top
    var items = messages.slice().reverse();
    items.forEach(function (msg) {
      var li = el("li", "text-msg");
      var hdr = el("div", "text-msg__header");
      var senderLabel = msg.sender === "desktop" ? "PC (Desktop)" : "Phone";
      var senderBadge = el("span", "text-msg__badge text-msg__badge--" + (msg.sender === "desktop" ? "desktop" : "phone"), senderLabel);
      var timeStr = "";
      try {
        timeStr = new Date(msg.createdAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
      } catch (e) { timeStr = ""; }
      var timeSpan = el("span", "", timeStr);
      hdr.appendChild(senderBadge);
      hdr.appendChild(timeSpan);
      li.appendChild(hdr);

      var body = el("div", "text-msg__content", msg.content);
      li.appendChild(body);

      var actions = el("div", "text-msg__actions");
      var copyBtn = el("button", "text-msg__btn", "Copy");
      copyBtn.type = "button";
      copyBtn.addEventListener("click", function () {
        copyToClipboard(msg.content, function () {
          copyBtn.textContent = "Copied!";
          setTimeout(function () { copyBtn.textContent = "Copy"; }, 1500);
        });
      });
      actions.appendChild(copyBtn);

      if (msg.isLink && msg.url) {
        var openBtn = el("a", "text-msg__btn", "Open Link");
        openBtn.href = msg.url;
        openBtn.target = "_blank";
        openBtn.rel = "noopener noreferrer";
        actions.appendChild(openBtn);
      }
      li.appendChild(actions);
      textMessagesEl.appendChild(li);
    });
  }

  function fetchTextMessages() {
    if (appState.ended || !token) return;
    api("/api/text").then(function (res) {
      if (appState.ended) return;
      var list = (res && Array.isArray(res.messages)) ? res.messages : (Array.isArray(res) ? res : []);
      textMessagesCache = list;
      renderTextMessages(textMessagesCache);
    }).catch(function () {
      // transient failures are ignored during background polling
    });
  }

  function scheduleTextPoll() {
    if (appState.ended) return;
    if (textPollTimer) {
      clearInterval(textPollTimer);
      textPollTimer = null;
    }
    fetchTextMessages();
    if (sseState.active) return;
    textPollTimer = setInterval(function () {
      if (appState.ended || sseState.active) {
        if (textPollTimer) { clearInterval(textPollTimer); textPollTimer = null; }
        return;
      }
      fetchTextMessages();
    }, 2500);
  }

  var quickTextInitialized = false;
  function initQuickText() {
    if (quickTextInitialized || !textForm || !textInput) return;
    quickTextInitialized = true;
    function updateSendBtn() {
      var len = textInput.value.length;
      var trimmed = textInput.value.trim();
      if (textCharCount) {
        textCharCount.textContent = len > 1024 ? Math.round(len / 1024) + " KB / 64 KB" : len + " / 64 KB";
      }
      if (textSendBtn) textSendBtn.disabled = trimmed.length === 0 || len > 65536;
    }
    textInput.addEventListener("input", updateSendBtn);
    textInput.addEventListener("keydown", function (e) {
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
        e.preventDefault();
        textForm.dispatchEvent(new Event("submit"));
      }
    });

    textForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var text = textInput.value.trim();
      if (!text || text.length > 65536) return;
      if (textSendBtn) textSendBtn.disabled = true;
      api("/api/text", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ content: text, text: text })
      }).then(function () {
        textInput.value = "";
        if (textCharCount) textCharCount.textContent = "0 / 64 KB";
        if (textSendBtn) textSendBtn.disabled = true;
        fetchTextMessages();
      }).catch(function (err) {
        if (textSendBtn) textSendBtn.disabled = false;
        alert("Failed to send text: " + ((err && err.message) || "Unknown error"));
      });
    });
  }

  function defaultBrowserDeviceName() {
    var ua = navigator.userAgent || "";
    if (/iPhone/i.test(ua)) return "iPhone Safari";
    if (/iPad/i.test(ua)) return "iPad Safari";
    if (/Android/i.test(ua)) return "Android Browser";
    return "Mobile Browser";
  }

  function showPairError(msg) {
    if (!pairError) return;
    pairError.textContent = msg || "";
    pairError.hidden = !msg;
  }

  function showReconnectError(msg) {
    if (!reconnectError) return;
    reconnectError.textContent = msg || "";
    reconnectError.hidden = !msg;
  }

  function setPairedUI(rec) {
    if (!trustPanel) return;
    if (rec && rec.deviceId) {
      if (trustBadge) {
        trustBadge.className = "badge badge--done";
        trustBadge.textContent = "Paired";
      }
      if (pairControls) pairControls.hidden = true;
      if (pairSasBox) pairSasBox.hidden = true;
      if (pairedInfoBox) pairedInfoBox.hidden = false;
      if (pairedMetaText) {
        pairedMetaText.textContent = "Trusted as \"" + (rec.deviceName || "This Browser") + "\". Bookmark the one-tap URL below to reconnect without scanning a new QR code.";
      }
      if (copyReconnectBtn) {
        copyReconnectBtn.onclick = function () {
          var bookmarkUrl = window.location.origin + "/#device=" + encodeURIComponent(rec.deviceId);
          copyToClipboard(bookmarkUrl, function () {
            copyReconnectBtn.textContent = "Copied Bookmark URL!";
            setTimeout(function () { copyReconnectBtn.textContent = "Copy One-Tap Bookmark URL"; }, 1800);
          });
        };
      }
      if (unpairLocalBtn) {
        unpairLocalBtn.onclick = function () {
          unpairLocalBtn.disabled = true;
          api("/api/devices/" + encodeURIComponent(rec.deviceId), { method: "DELETE" }).catch(function () {})
            .then(function () {
              return window.FlitnixDeviceCrypto.removePairedHost(rec.deviceId);
            })
            .then(function () {
              setPairedUI(null);
            })
            .finally(function () {
              unpairLocalBtn.disabled = false;
            });
        };
      }
      return;
    }
    if (trustBadge) {
      trustBadge.className = "badge badge--waiting";
      trustBadge.textContent = "Not paired";
    }
    if (pairControls) pairControls.hidden = false;
    if (pairSasBox) pairSasBox.hidden = true;
    if (pairedInfoBox) pairedInfoBox.hidden = true;
  }

  function setPairingStorageUnavailableUI(reason) {
    if (trustBadge) {
      trustBadge.className = "badge badge--waiting";
      trustBadge.textContent = "Unavailable";
    }
    if (trustDesc) {
      trustDesc.textContent = reason || "Trusted device pairing requires persistent IndexedDB storage and is disabled in private/blocked browser modes. QR and 6-digit codes continue working normally.";
    }
    if (pairControls) pairControls.hidden = true;
    if (pairSasBox) pairSasBox.hidden = true;
    if (pairedInfoBox) pairedInfoBox.hidden = true;
    if (reconnectPanel) reconnectPanel.hidden = true;
  }

  var trustedPairingBound = false;
  function initTrustedPairingUI() {
    if (!trustPanel) return;
    var cryptoApi = window.FlitnixDeviceCrypto;
    if (!cryptoApi || typeof indexedDB === "undefined") {
      setPairingStorageUnavailableUI();
      return;
    }
    if (pairDeviceNameInput && !pairDeviceNameInput.value) {
      pairDeviceNameInput.value = defaultBrowserDeviceName();
    }
    cryptoApi.probeStorage().then(function () {
      return Promise.all([
        cryptoApi.listPairedHostsForOrigin(window.location.origin),
        cryptoApi.hasValidIdentity()
      ]);
    }).then(function (res) {
      var hosts = res[0];
      var hasIdentity = res[1];
      var match = (hosts && hosts.length > 0) ? hosts[0] : null;
      if (!match) {
        setPairedUI(null);
        return;
      }
      if (!hasIdentity) {
        // Key missing or corrupt -> purge orphaned host record and fail closed.
        return cryptoApi.removePairedHost(match.deviceId).then(function () { setPairedUI(null); });
      }
      return api("/api/devices").then(function (list) {
        var enrolled = Array.isArray(list) && list.some(function (d) { return d && d.id === match.deviceId; });
        if (!enrolled) {
          return cryptoApi.removePairedHost(match.deviceId).then(function () { setPairedUI(null); });
        }
        setPairedUI(match);
      }).catch(function () {
        setPairedUI(match);
      });
    }).catch(function () {
      setPairingStorageUnavailableUI();
    });

    if (trustedPairingBound || !pairStartBtn) return;
    trustedPairingBound = true;
    pairStartBtn.addEventListener("click", function () {
      var deviceName = (pairDeviceNameInput && pairDeviceNameInput.value.trim()) || defaultBrowserDeviceName();
      showPairError("");
      pairStartBtn.disabled = true;
      var pubIdentity;
      var eph;
      var challengeResp;
      cryptoApi.probeStorage().then(function () {
        return cryptoApi.ensurePublicIdentity();
      }).then(function (idView) {
        pubIdentity = idView;
        eph = cryptoApi.createEphemeralPairingData();
        return api("/api/pair/challenge", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            clientPublicKey: pubIdentity.publicKeyHex,
            clientCommitment: eph.commitmentHex
          })
        });
      }).then(function (chal) {
        challengeResp = chal;
        return api("/api/pair/reveal", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            pairingNonce: chal.pairingNonce,
            clientEphemeralKey: eph.ephemeralPublicKeyHex,
            clientSalt: eph.saltHex
          })
        });
      }).then(function (rev) {
        return cryptoApi.completeHostRevealWithStoredIdentity({
          token: token,
          expectedHostIdHex: challengeResp.hostId,
          hostPublicKeyHex: challengeResp.hostPublicKey,
          hostCommitmentHex: challengeResp.hostCommitment,
          hostEphemeralHex: rev.hostEphemeralKey,
          hostSaltHex: rev.hostSalt,
          hostProofHex: rev.hostProof,
          pairingNonceHex: challengeResp.pairingNonce,
          clientCommitmentHex: eph.commitmentHex,
          clientEphemeralPublicKey: eph.ephemeralPublicKey,
          clientEphemeralSecretKey: eph.ephemeralSecretKey
        });
      }).then(function (verified) {
        if (pairSasCode) pairSasCode.textContent = verified.sas;
        if (pairStatusText) pairStatusText.textContent = "Confirm this code on the Flitnix desktop prompt to approve…";
        if (pairSasBox) pairSasBox.hidden = false;

        return api("/api/pair/request", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            deviceName: deviceName,
            clientPublicKey: pubIdentity.publicKeyHex,
            pairingNonce: challengeResp.pairingNonce,
            clientProof: verified.clientProofHex
          })
        });
      }).then(function (enrolled) {
        if (!enrolled || !enrolled.deviceId) {
          throw new Error("Desktop rejected pairing or returned invalid response");
        }
        return cryptoApi.savePairedHost({
          origin: window.location.origin,
          hostId: challengeResp.hostId,
          deviceId: enrolled.deviceId,
          deviceName: deviceName,
          hostPublicKey: challengeResp.hostPublicKey
        }).catch(function (saveErr) {
          // Roll back desktop enrollment if persistent IndexedDB save fails so we never leave half-paired state.
          return api("/api/devices/" + encodeURIComponent(enrolled.deviceId), { method: "DELETE" })
            .catch(function () {})
            .then(function () { throw saveErr; });
        }).then(function (saved) {
          try {
            if (window.history && window.history.replaceState) {
              window.history.replaceState(null, "", "#device=" + encodeURIComponent(enrolled.deviceId));
            }
          } catch (_) {}
          setPairedUI(saved);
        });
      }).catch(function (err) {
        if (pairSasBox) pairSasBox.hidden = true;
        showPairError((err && err.message) || "Pairing failed.");
      }).finally(function () {
        pairStartBtn.disabled = false;
      });
    });
  }

  function performOneTapReconnect(rec) {
    var cryptoApi = window.FlitnixDeviceCrypto;
    if (!cryptoApi || !rec || !rec.deviceId || !rec.hostId) return Promise.reject(new Error("Missing paired device"));
    showReconnectError("");
    if (reconnectBtn) reconnectBtn.disabled = true;
    var challengeData;
    return cryptoApi.probeStorage().then(function () {
      return cryptoApi.hasValidIdentity();
    }).then(function (hasIdentity) {
      if (!hasIdentity) {
        throw new Error("Device signing key not found in browser storage. Pair this browser again.");
      }
      return fetch("/api/device-sessions/challenge", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify({ deviceId: rec.deviceId }),
        cache: "no-store"
      });
    }).then(function (res) {
      return readBody(res).then(function (body) {
        if (res.status >= 200 && res.status < 300) return body;
        var err = new Error((body && body.error) || ("Challenge failed (" + res.status + ")"));
        err.code = body && body.code;
        err.status = res.status;
        throw err;
      });
    }).then(function (chal) {
      if (!chal || String(chal.hostId || "").toLowerCase() !== String(rec.hostId).toLowerCase() ||
          String(chal.deviceId || "").toLowerCase() !== String(rec.deviceId).toLowerCase()) {
        throw new Error("Host identity mismatch during reconnect challenge; refused to sign.");
      }
      challengeData = chal;
      return cryptoApi.signDeviceSessionChallengeWithStoredIdentity({
        expectedOrigin: window.location.origin,
        hostId: chal.hostId,
        deviceId: chal.deviceId,
        nonce: chal.nonce,
        timestamp: chal.timestamp
      });
    }).then(function (signature) {
      return fetch("/api/device-sessions/verify", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify({
          deviceId: challengeData.deviceId,
          hostId: challengeData.hostId,
          nonce: challengeData.nonce,
          timestamp: challengeData.timestamp,
          signature: signature
        }),
        cache: "no-store"
      });
    }).then(function (res) {
      return readBody(res).then(function (body) {
        if (res.status >= 200 && res.status < 300 && body && body.token) return body;
        var err = new Error((body && body.error) || ("Verification failed (" + res.status + ")"));
        err.code = body && body.code;
        err.status = res.status;
        throw err;
      });
    }).then(function (sessionResp) {
      token = sessionResp.token;
      if (sessionResp.deviceId) mobilePingState.deviceId = sessionResp.deviceId;
      try {
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, "", "#device=" + encodeURIComponent(sessionResp.deviceId));
        }
      } catch (_) {}
      startConnectedSession();
    }).catch(function (err) {
      if (err && err.code === "device_revoked") {
        cryptoApi.removePairedHost(rec.deviceId).catch(function () {});
        if (reconnectPanel) reconnectPanel.hidden = true;
        showCodeError("This browser's trusted pairing was removed on the desktop. Scan QR or use a 6-digit code.");
      } else {
        showReconnectError((err && err.message) || "Reconnect failed.");
      }
    }).finally(function () {
      if (reconnectBtn) reconnectBtn.disabled = false;
    });
  }

  function initOneTapReconnect() {
    var cryptoApi = window.FlitnixDeviceCrypto;
    if (!cryptoApi || typeof indexedDB === "undefined" || !reconnectPanel) {
      if (reconnectPanel) reconnectPanel.hidden = true;
      return;
    }
    cryptoApi.probeStorage().then(function () {
      var lookup = requestedDeviceId
        ? cryptoApi.getPairedHostByDeviceId(requestedDeviceId)
        : cryptoApi.listPairedHostsForOrigin(window.location.origin).then(function (list) {
            return (list && list.length > 0) ? list[0] : null;
          });
      return Promise.all([lookup, cryptoApi.hasValidIdentity()]);
    }).then(function (res) {
      var rec = res[0];
      var hasIdentity = res[1];
      if (!rec || !rec.deviceId || !hasIdentity || rec.origin !== window.location.origin) {
        reconnectPanel.hidden = true;
        return;
      }
      if (reconnectLabel) {
        reconnectLabel.textContent = "Paired browser detected (" + (rec.deviceName || "Trusted Device") + ")";
      }
      reconnectPanel.hidden = false;
      if (reconnectBtn) {
        reconnectBtn.onclick = function () { performOneTapReconnect(rec); };
      }
      if (reconnectForgetBtn) {
        reconnectForgetBtn.onclick = function () {
          cryptoApi.removePairedHost(rec.deviceId).then(function () {
            reconnectPanel.hidden = true;
            try {
              if (window.history && window.history.replaceState) {
                window.history.replaceState(null, "", window.location.pathname + window.location.search);
              }
            } catch (_) {}
          }).catch(function () {
            reconnectPanel.hidden = true;
          });
        };
      }
      if (requestedDeviceId && rec.deviceId === requestedDeviceId) {
        performOneTapReconnect(rec);
      }
    }).catch(function () {
      reconnectPanel.hidden = true;
    });
  }

  function applyIncomingClipboardItem(item) {
    if (!item || !item.content) return;
    clipboardLatestItem = item;
    if (clipboardLatestPreview) {
      var snippet = item.content.length > 140 ? (item.content.slice(0, 140) + "…") : item.content;
      clipboardLatestPreview.textContent = "Synced from " + (item.originName || "Desktop") + " (" + item.sizeBytes + " B): " + snippet;
      clipboardLatestPreview.hidden = false;
    }
    if (clipboardCopyLatestBtn) {
      clipboardCopyLatestBtn.hidden = false;
    }
  }

  function refreshClipboardSyncStatus() {
    if (!clipboardBadge) return;
    api("/api/clipboard").then(function (st) {
      if (!st || !st.enabled) {
        clipboardBadge.textContent = "Off";
        clipboardBadge.className = "badge badge--waiting";
        if (clipboardPushBtn) clipboardPushBtn.disabled = true;
        if (clipboardDesc) clipboardDesc.textContent = "Automatic clipboard sync is disabled on desktop. Turn it on in Settings or desktop Quick Text to sync with trusted devices.";
        return;
      }
      if (st.paused) {
        clipboardBadge.textContent = "Paused";
        clipboardBadge.className = "badge badge--waiting";
        if (clipboardPushBtn) clipboardPushBtn.disabled = true;
        if (clipboardDesc) clipboardDesc.textContent = "Clipboard sync is currently paused on the desktop.";
        return;
      }
      clipboardBadge.textContent = "Active";
      clipboardBadge.className = "badge badge--approved";
      if (clipboardPushBtn) clipboardPushBtn.disabled = false;
      if (clipboardDesc) {
        clipboardDesc.textContent = st.unsupportedReason
          ? st.unsupportedReason + " You can still tap Send Phone Clipboard or Copy Received."
          : "Enabled for this trusted browser. Tap Send Phone Clipboard to push mobile clipboard text (up to 64 KB); nothing is written to history.";
      }
      if (st.latest && st.latest.content) {
        applyIncomingClipboardItem(st.latest);
      }
    }).catch(function (err) {
      if (err && err.code === "trusted_device_required") {
        clipboardBadge.textContent = "Trusted Only";
        clipboardBadge.className = "badge badge--waiting";
        if (clipboardPushBtn) clipboardPushBtn.disabled = true;
        if (clipboardDesc) clipboardDesc.textContent = "Pair this browser under Trusted Devices below to opt into clipboard synchronization.";
      }
    });
  }

  if (clipboardCopyLatestBtn) {
    clipboardCopyLatestBtn.addEventListener("click", function () {
      if (!clipboardLatestItem || !clipboardLatestItem.content) return;
      copyToClipboard(clipboardLatestItem.content, function () {
        showAwarenessBanner("Copied synced clipboard text (" + clipboardLatestItem.sizeBytes + " B) to your device clipboard.");
      }, function () {
        showAwarenessBanner("Browser blocked automatic clipboard write — select the text above manually.");
      });
    });
  }

  if (clipboardPushBtn) {
    clipboardPushBtn.addEventListener("click", function () {
      if (!navigator.clipboard || typeof navigator.clipboard.readText !== "function") {
        showAwarenessBanner("Your browser does not expose navigator.clipboard.readText() on this connection (HTTPS/user permission required). Use Quick Text instead.");
        return;
      }
      clipboardPushBtn.disabled = true;
      navigator.clipboard.readText().then(function (txt) {
        if (!txt) {
          showAwarenessBanner("Your clipboard is empty.");
          return;
        }
        return api("/api/clipboard", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ content: txt })
        }).then(function () {
          showAwarenessBanner("Sent phone clipboard to desktop trusted sync.");
        });
      }).catch(function (err) {
        showAwarenessBanner((err && err.message) || "Clipboard access denied by browser permissions.");
      }).finally(function () {
        clipboardPushBtn.disabled = false;
      });
    });
  }

  function finishPinUnlockFlow() {
    if (pinUnlockCard) pinUnlockCard.hidden = true;
    setStatus("ready", "Connected — pick files to send or download the shared ones");
    flowEl.hidden = false;
    updateAwarenessUI();
    initTrustedPairingUI();
    refreshFiles();
    initQuickText();
    refreshClipboardSyncStatus();
    connectEvents();
    scheduleTextPoll();
    refreshShareTargetButtons();
  }

  function showPinUnlockError(msg) {
    if (!pinUnlockError) return;
    pinUnlockError.textContent = msg || "";
    pinUnlockError.hidden = !msg;
  }

  if (pinUnlockForm && pinUnlockInput) {
    pinUnlockForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var pin = pinUnlockInput.value;
      if (!pin.trim()) {
        showPinUnlockError("Enter the session PIN.");
        return;
      }
      showPinUnlockError("");
      if (pinUnlockBtn) pinUnlockBtn.disabled = true;
      api("/api/pin/verify", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ pin: pin })
      }).then(function () {
        pinUnlockInput.value = "";
        finishPinUnlockFlow();
      }).catch(function (err) {
        showPinUnlockError((err && err.message) || "Incorrect PIN.");
      }).finally(function () {
        if (pinUnlockBtn) pinUnlockBtn.disabled = false;
      });
    });
  }

  function startConnectedSession() {
    appState.ended = false;
    if (rescanCard) rescanCard.hidden = true;
    api("/api/pin/status").then(function (st) {
      if (st && st.pinRequired && !st.pinUnlocked) {
        if (flowEl) flowEl.hidden = true;
        if (pinUnlockCard) pinUnlockCard.hidden = false;
        setStatus("checking", "Session PIN required");
        if (pinUnlockInput) {
          try { pinUnlockInput.focus(); } catch (_) {}
        }
        return;
      }
      finishPinUnlockFlow();
    }).catch(function () {
      finishPinUnlockFlow();
    });
  }

  function showCodeError(msg) {
    if (!connectCodeError) return;
    connectCodeError.textContent = msg || "";
    connectCodeError.hidden = !msg;
  }

  function setupConnectCodeForm() {
    if (!connectCodeForm || !connectCodeInput) return;
    connectCodeInput.addEventListener("input", function () {
      var digits = (connectCodeInput.value || "").replace(/\D+/g, "").slice(0, 6);
      connectCodeInput.value = digits.length > 3 ? (digits.slice(0, 3) + " " + digits.slice(3)) : digits;
      showCodeError("");
    });
    connectCodeForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var digits = (connectCodeInput.value || "").replace(/\D+/g, "");
      if (digits.length !== 6) {
        showCodeError("Enter all 6 digits shown on the Flitnix desktop.");
        return;
      }
      showCodeError("");
      if (connectCodeBtn) connectCodeBtn.disabled = true;
      fetch("/api/connect-code", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify({ code: digits }),
        cache: "no-store"
      }).then(function (res) {
        return readBody(res).then(function (body) {
          if (res.status >= 200 && res.status < 300 && body && body.token) {
            return body;
          }
          var errMsg = (body && body.error) ? body.error : ("Could not connect (" + res.status + ")");
          throw new Error(errMsg);
        });
      }).then(function (body) {
        token = body.token;
        connectCodeInput.value = "";
        try {
          if (window.history && window.history.replaceState) {
            window.history.replaceState(null, "", window.location.pathname + window.location.search);
          }
        } catch (_) {}
        startConnectedSession();
      }).catch(function (err) {
        showCodeError((err && err.message) || "Invalid connection code.");
      }).finally(function () {
        if (connectCodeBtn) connectCodeBtn.disabled = false;
      });
    });
  }

  // ------------------------------------------------------------------
  // PWA Registration & Web Share Target (G12)
  // ------------------------------------------------------------------
  var SHARE_DB_NAME = "flitnix-share-target";
  var SHARE_STORE_NAME = "pending";
  var pendingShare = null;
  var deferredInstallPrompt = null;

  var pwaStatusBadge = document.getElementById("pwa-status-badge");
  var pwaStatusDesc = document.getElementById("pwa-status-desc");
  var pwaActions = document.getElementById("pwa-actions");
  var pwaInstallBtn = document.getElementById("pwa-install-btn");
  var shareTargetCard = document.getElementById("share-target-card");
  var shareTargetBadge = document.getElementById("share-target-badge");
  var shareTargetSummary = document.getElementById("share-target-summary");
  var shareTargetList = document.getElementById("share-target-list");
  var shareTargetTextBox = document.getElementById("share-target-text-box");
  var shareTargetConnectHint = document.getElementById("share-target-connect-hint");
  var shareTargetConfirmFilesBtn = document.getElementById("share-target-confirm-files");
  var shareTargetConfirmTextBtn = document.getElementById("share-target-confirm-text");
  var shareTargetDiscardBtn = document.getElementById("share-target-discard");

  function formatShareBytes(bytes) {
    if (typeof bytes !== "number" || isNaN(bytes) || bytes < 0) return "0 B";
    if (bytes < 1024) return bytes + " B";
    if (bytes < 1048576) return (bytes / 1024).toFixed(1) + " KB";
    if (bytes < 1073741824) return (bytes / 1048576).toFixed(1) + " MB";
    return (bytes / 1073741824).toFixed(2) + " GB";
  }

  function isIOSBrowser() {
    var ua = navigator.userAgent || "";
    return /iPhone|iPad|iPod/i.test(ua) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  }

  function isStandalonePWA() {
    return (window.matchMedia && window.matchMedia("(display-mode: standalone)").matches) ||
      window.navigator.standalone === true;
  }

  function refreshShareTargetButtons() {
    if (!shareTargetCard || !pendingShare) return;
    var connected = !!(token && !appState.ended);
    var hasFiles = !!(pendingShare.files && pendingShare.files.length > 0);
    var combinedText = buildSharedText(pendingShare);
    if (shareTargetConnectHint) shareTargetConnectHint.hidden = connected;
    if (shareTargetConfirmFilesBtn) {
      shareTargetConfirmFilesBtn.hidden = !hasFiles;
      shareTargetConfirmFilesBtn.disabled = !connected;
    }
    if (shareTargetConfirmTextBtn) {
      shareTargetConfirmTextBtn.hidden = !combinedText;
      shareTargetConfirmTextBtn.disabled = !connected;
    }
    if (shareTargetBadge) {
      shareTargetBadge.textContent = connected ? "Ready to confirm" : "Connect to send";
    }
  }

  function buildSharedText(rec) {
    if (!rec) return "";
    var parts = [];
    if (rec.title && rec.title.trim()) parts.push(rec.title.trim());
    if (rec.text && rec.text.trim()) parts.push(rec.text.trim());
    if (rec.url && rec.url.trim()) {
      var u = rec.url.trim();
      if (parts.indexOf(u) === -1 && (!rec.text || rec.text.indexOf(u) === -1)) {
        parts.push(u);
      }
    }
    return parts.join("\n").trim();
  }

  function clearShareTargetUI() {
    pendingShare = null;
    if (shareTargetCard) shareTargetCard.hidden = true;
    if (shareTargetList) shareTargetList.innerHTML = "";
    if (shareTargetTextBox) shareTargetTextBox.textContent = "";
  }

  function consumePendingShareFromIDB(shareId) {
    if (typeof indexedDB === "undefined" || !shareId) return Promise.resolve(null);
    return new Promise(function (resolve) {
      var req = indexedDB.open(SHARE_DB_NAME, 1);
      req.onupgradeneeded = function () {
        var db = req.result;
        if (!db.objectStoreNames.contains(SHARE_STORE_NAME)) {
          db.createObjectStore(SHARE_STORE_NAME, { keyPath: "id" });
        }
      };
      req.onerror = function () { resolve(null); };
      req.onsuccess = function () {
        var db = req.result;
        try {
          var tx = db.transaction(SHARE_STORE_NAME, "readwrite");
          var store = tx.objectStore(SHARE_STORE_NAME);
          var getReq = store.get(shareId);
          getReq.onsuccess = function () {
            var rec = getReq.result || null;
            store.delete(shareId);
            tx.oncomplete = function () { db.close(); resolve(rec); };
            tx.onerror = function () { db.close(); resolve(rec); };
          };
          getReq.onerror = function () { db.close(); resolve(null); };
        } catch (_) {
          db.close();
          resolve(null);
        }
      };
    });
  }

  function showPendingShare(rec) {
    if (!rec || !shareTargetCard) return;
    var hasFiles = !!(rec.files && rec.files.length > 0);
    var combinedText = buildSharedText(rec);
    if (!hasFiles && !combinedText) return;

    pendingShare = rec;
    var summaryParts = [];
    if (hasFiles) {
      summaryParts.push(rec.files.length + (rec.files.length === 1 ? " shared file" : " shared files"));
    }
    if (combinedText) {
      summaryParts.push("shared text/link");
    }
    if (shareTargetSummary) {
      shareTargetSummary.textContent = "Received " + summaryParts.join(" and ") + " from your device Share Sheet. Confirm below before transmitting to desktop.";
    }
    if (shareTargetList) {
      shareTargetList.innerHTML = "";
      if (hasFiles) {
        rec.files.forEach(function (f) {
          var li = document.createElement("li");
          li.textContent = (f.name || "file") + " (" + formatShareBytes(f.size) + ")";
          shareTargetList.appendChild(li);
        });
        shareTargetList.hidden = false;
      } else {
        shareTargetList.hidden = true;
      }
    }
    if (shareTargetTextBox) {
      if (combinedText) {
        shareTargetTextBox.textContent = combinedText;
        shareTargetTextBox.hidden = false;
      } else {
        shareTargetTextBox.textContent = "";
        shareTargetTextBox.hidden = true;
      }
    }
    shareTargetCard.hidden = false;
    refreshShareTargetButtons();
  }

  function initPWAAndShareTarget() {
    var secure = !!window.isSecureContext;
    var swSupported = secure && ("serviceWorker" in navigator);
    var ios = isIOSBrowser();
    var standalone = isStandalonePWA();

    if (pwaStatusBadge && pwaStatusDesc) {
      if (swSupported) {
        navigator.serviceWorker.register("/sw.js", { scope: "/" }).catch(function () {});
        if (standalone) {
          pwaStatusBadge.textContent = ios ? "Installed (iOS Web App)" : "Installed PWA";
          pwaStatusBadge.className = "badge badge--ready";
        } else {
          pwaStatusBadge.textContent = "PWA & Share Ready";
          pwaStatusBadge.className = "badge badge--ready";
        }
        if (ios) {
          pwaStatusDesc.textContent = "Installed/secure origin active. On iOS Safari, you can add Flitnix via Share → Add to Home Screen; iOS does not support Web Share Target POST from the system Share Sheet, so pick files inside Flitnix.";
        } else {
          pwaStatusDesc.textContent = "Secure origin active. Install Flitnix on Android Chrome/Edge to appear in your phone's OS Share Sheet for photos, files, text, and links.";
        }
      } else {
        pwaStatusBadge.textContent = "HTTP Origin";
        pwaStatusBadge.className = "badge badge--waiting";
        pwaStatusDesc.textContent = "Plain LAN HTTP origin: Add to Home Screen bookmark works, but Service Worker offline shell and OS Web Share Target require HTTPS (enable Optional Local HTTPS in Desktop Settings → Network) or localhost.";
      }
    }

    window.addEventListener("beforeinstallprompt", function (e) {
      e.preventDefault();
      deferredInstallPrompt = e;
      if (pwaActions && pwaInstallBtn) {
        pwaActions.hidden = false;
        pwaInstallBtn.onclick = function () {
          if (!deferredInstallPrompt) return;
          deferredInstallPrompt.prompt();
          deferredInstallPrompt.userChoice.finally(function () {
            deferredInstallPrompt = null;
            if (pwaActions) pwaActions.hidden = true;
          });
        };
      }
    });

    if (shareTargetConfirmFilesBtn) {
      shareTargetConfirmFilesBtn.addEventListener("click", function () {
        if (!pendingShare || !pendingShare.files || !pendingShare.files.length || !token || appState.ended) return;
        var filesToSend = pendingShare.files.slice();
        var hasText = !!buildSharedText(pendingShare);
        if (!hasText) {
          clearShareTargetUI();
        } else {
          pendingShare.files = [];
          shareTargetConfirmFilesBtn.hidden = true;
          if (shareTargetList) shareTargetList.hidden = true;
        }
        addFiles(filesToSend, "");
      });
    }

    if (shareTargetConfirmTextBtn) {
      shareTargetConfirmTextBtn.addEventListener("click", function () {
        if (!pendingShare || !token || appState.ended || !textInput) return;
        var sharedTxt = buildSharedText(pendingShare);
        if (!sharedTxt) return;
        textInput.value = sharedTxt.slice(0, 65536);
        textInput.dispatchEvent(new Event("input"));
        textInput.focus();
        clearShareTargetUI();
      });
    }

    if (shareTargetDiscardBtn) {
      shareTargetDiscardBtn.addEventListener("click", clearShareTargetUI);
    }

    window.addEventListener("online", function () {
      if (token && !appState.ended) {
        reconcileAfterEventStream();
      }
    });
    window.addEventListener("offline", function () {
      showAwarenessBanner("Network connection offline. Flitnix will reconnect automatically when local Wi-Fi returns.");
    });

    try {
      var params = new URLSearchParams(window.location.search || "");
      var sharedId = params.get("shared");
      var shareNotice = params.get("share_notice");
      var shareError = params.get("share_error");
      if (sharedId || shareNotice || shareError) {
        var cleanUrl = window.location.pathname + (window.location.hash || "");
        if (window.history && window.history.replaceState) {
          window.history.replaceState(null, "", cleanUrl);
        }
      }
      if (sharedId) {
        consumePendingShareFromIDB(sharedId).then(function (rec) {
          if (rec) showPendingShare(rec);
        });
      } else if (shareNotice === "sw_required") {
        showAwarenessBanner("Web Share Target requires the HTTPS PWA Service Worker. Enable Local HTTPS in Desktop Settings and install the Flitnix PWA.");
      } else if (shareError) {
        showAwarenessBanner("Could not read shared items from your device. Please pick files directly inside Flitnix.");
      }
    } catch (_) {}
  }

  // ------------------------------------------------------------------
  // Find My Device / Ping Alerts (G32) — local alert only, user opt-in
  // ------------------------------------------------------------------
  var mobilePingState = { audioEnabled: false, muted: false, audioCtx: null, deviceId: "" };

  function playMobilePingChime() {
    if (!mobilePingState.audioEnabled || mobilePingState.muted) return;
    try {
      var AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) return;
      if (!mobilePingState.audioCtx) {
        mobilePingState.audioCtx = new AC();
      }
      var ctx = mobilePingState.audioCtx;
      if (ctx.state === "suspended" && typeof ctx.resume === "function") {
        ctx.resume().catch(function () {});
      }
      var now = ctx.currentTime;
      [880, 1174.66, 880].forEach(function (freq, idx) {
        var osc = ctx.createOscillator();
        var gain = ctx.createGain();
        osc.type = "sine";
        osc.frequency.setValueAtTime(freq, now + idx * 0.16);
        gain.gain.setValueAtTime(0.001, now + idx * 0.16);
        gain.gain.exponentialRampToValueAtTime(0.25, now + idx * 0.16 + 0.02);
        gain.gain.exponentialRampToValueAtTime(0.001, now + idx * 0.16 + 0.14);
        osc.connect(gain);
        gain.connect(ctx.destination);
        osc.start(now + idx * 0.16);
        osc.stop(now + idx * 0.16 + 0.15);
      });
    } catch (_) {}
  }

  function handleIncomingPingAlert(payload) {
    if (mobilePingState.muted) return;
    // A targeted ping is only shown on the named device; broadcasts omit the
    // field and still reach every connected session.
    var target = payload && payload.targetDeviceId ? String(payload.targetDeviceId) : "";
    if (target && mobilePingState.deviceId && target.toLowerCase() !== mobilePingState.deviceId.toLowerCase()) return;
    var banner = document.getElementById("ping-alert-banner");
    var bannerText = document.getElementById("ping-alert-banner-text");
    var msg = (payload && payload.message) ? payload.message : "Find My Device ping from Desktop!";
    if (banner && bannerText) {
      bannerText.textContent = "🔔 " + msg;
      banner.hidden = false;
    }
    showAwarenessBanner("🔔 " + msg);
    if (mobilePingState.audioEnabled && typeof navigator !== "undefined" && typeof navigator.vibrate === "function") {
      try { navigator.vibrate([200, 100, 200, 100, 300]); } catch (_) {}
    }
    playMobilePingChime();
  }

  var mobilePingControlsInitialized = false;
  function initMobilePingControls() {
    // This helper is reached from two boot paths. Registering twice makes one
    // "Ping Desktop" tap send two requests (the second gets a 429) and makes
    // mute toggles double-fire.
    if (mobilePingControlsInitialized) return;
    mobilePingControlsInitialized = true;
    var enableBtn = document.getElementById("ping-audio-enable-btn");
    var muteBtn = document.getElementById("ping-mute-btn");
    var pingDesktopBtn = document.getElementById("ping-desktop-btn");
    var dismissBtn = document.getElementById("ping-alert-dismiss");
    var banner = document.getElementById("ping-alert-banner");

    if (enableBtn) {
      enableBtn.addEventListener("click", function () {
        mobilePingState.audioEnabled = !mobilePingState.audioEnabled;
        if (mobilePingState.audioEnabled) {
          mobilePingState.muted = false;
          try {
            var AC = window.AudioContext || window.webkitAudioContext;
            if (AC && !mobilePingState.audioCtx) {
              mobilePingState.audioCtx = new AC();
            }
            if (mobilePingState.audioCtx && typeof mobilePingState.audioCtx.resume === "function") {
              mobilePingState.audioCtx.resume().catch(function () {});
            }
          } catch (_) {}
          enableBtn.textContent = "Ping Audio/Vibrate: On";
          if (muteBtn) muteBtn.hidden = false;
        } else {
          enableBtn.textContent = "Enable Ping Alerts";
        }
      });
    }
    if (muteBtn) {
      muteBtn.addEventListener("click", function () {
        mobilePingState.muted = !mobilePingState.muted;
        muteBtn.textContent = mobilePingState.muted ? "Unmute Alerts" : "Mute Alerts";
        if (mobilePingState.muted && banner) banner.hidden = true;
      });
    }
    if (dismissBtn && banner) {
      dismissBtn.addEventListener("click", function () {
        banner.hidden = true;
      });
    }
    if (pingDesktopBtn) {
      pingDesktopBtn.addEventListener("click", function () {
        api("/api/ping-alert", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ message: "Ping from phone browser" })
        }).then(function (res) {
          if (res && res.muted) {
            showAwarenessBanner("Desktop ping alerts are muted by the host.");
          } else {
            showAwarenessBanner("Ping sent to Flitnix desktop.");
          }
        }).catch(function (err) {
          showAwarenessBanner((err && err.message) || "Ping failed.");
        });
      });
    }
  }

  // ------------------------------------------------------------------
  // Boot
  // ------------------------------------------------------------------
  function boot() {
    var footnote = document.getElementById("transport-footnote");
    if (footnote) {
      if (window.location.protocol === "https:") {
        footnote.textContent = "Connected via Local HTTPS (TLS 1.3 encrypted transport on your local network).";
      } else {
        footnote.textContent = "Connected via LAN HTTP (unencrypted local network transport) — connect only on networks and devices you trust.";
      }
    }
    initPWAAndShareTarget();
    setupConnectCodeForm();
    var remoteConnectBtn = document.getElementById("remote-connect-btn");
    var remoteSigInput = document.getElementById("remote-sig-input");
    var remoteTokInput = document.getElementById("remote-token-input");
    var remoteErrEl = document.getElementById("remote-connect-error");
    if (remoteConnectBtn) {
      remoteConnectBtn.addEventListener("click", function () {
        var sig = remoteSigInput ? remoteSigInput.value.trim() : "";
        var tok = remoteTokInput ? remoteTokInput.value.trim() : "";
        if (!sig || !tok) {
          if (remoteErrEl) {
            remoteErrEl.textContent = "Enter both signaling URL and session token/secret.";
            remoteErrEl.hidden = false;
          }
          return;
        }
        if (remoteErrEl) remoteErrEl.hidden = true;
        token = tok;
        remoteConfig = { signalingUrl: sig };
        activateRemoteFallback(remoteConfig).then(function () {
          startConnectedSession();
        }).catch(function (err) {
          if (remoteErrEl) {
            remoteErrEl.textContent = (err && err.message) || "WebRTC connection failed.";
            remoteErrEl.hidden = false;
          }
        });
      });
    }
    pickBtn.addEventListener("click", function () { fileInput.click(); });
    if (folderInput && pickFolderBtn &&
        "webkitdirectory" in HTMLInputElement.prototype) {
      pickFolderBtn.hidden = false;
      pickFolderBtn.addEventListener("click", function () { folderInput.click(); });
      folderInput.addEventListener("change", function () {
        var files = Array.prototype.slice.call(folderInput.files || []);
        var roots = files.map(function (f) {
          var path = f.webkitRelativePath || "";
          return path.split("/")[0] || "";
        });
        var root = roots[0];
        if (!root || roots.some(function (candidate) { return candidate !== root; }) ||
            files.some(function (f) {
              return !f.webkitRelativePath ||
                f.webkitRelativePath.split("/").length < 2;
            })) {
          setStatus("error", "The selected folder could not be read safely. Please try again.");
          folderInput.value = "";
          return;
        }
        addFiles(files, root);
        folderInput.value = "";
      });
    }
    fileInput.addEventListener("change", function () {
      addFiles(fileInput.files, "");
      fileInput.value = "";
    });
    if (mediaPresetSelect && mediaPresetWarning && typeof window.FlitnixMediaOptimize !== "undefined") {
      mediaPresetSelect.addEventListener("change", function () {
        var info = window.FlitnixMediaOptimize.describePreset(mediaPresetSelect.value);
        if (info.preset === "original") {
          mediaPresetWarning.hidden = true;
          mediaPresetWarning.textContent = "";
        } else {
          mediaPresetWarning.hidden = false;
          mediaPresetWarning.textContent = "Output: " + info.outputFormat + " · " + info.outputResolution + ". " + info.qualityWarning + " " + info.metadataWarning + " " + info.videoNote;
        }
      });
    }
    initMobilePingControls();
    var sendPanel = document.getElementById("send-panel");
    if (sendPanel) {
      sendPanel.addEventListener("dragover", function (e) {
        e.preventDefault();
        sendPanel.classList.add("panel--dragover");
      });
      sendPanel.addEventListener("dragleave", function () {
        sendPanel.classList.remove("panel--dragover");
      });
      sendPanel.addEventListener("drop", function (e) {
        e.preventDefault();
        sendPanel.classList.remove("panel--dragover");
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          addFiles(e.dataTransfer.files, "");
        }
      });
    }
    refreshBtn.addEventListener("click", refreshFiles);
    downloadSelectedBtn.addEventListener("click", function () {
      if (browseState.source) {
        var ids = Object.keys(browseState.selected);
        if (!ids.length) return;
        var label = ids.length === 1 ? (browseState.itemNames[ids[0]] || "selected file") : (browseState.source.name + ".zip");
        downloadSelectedFolderItems(browseState.source, ids, [{ id: ids[0], name: label }], downloadSelectedBtn);
        return;
      }
      var selected = Array.prototype.slice.call(filesEl.querySelectorAll(".source-check:checked"));
      var sources = selected.map(function (input) {
        return { id: input.value, name: input.getAttribute("aria-label") || "selected source" };
      });
      if (sources.length) downloadSources(sources, downloadSelectedBtn);
    });

    initMobilePingControls();
    if (!token) {
      // No pairing token in this load. No session was ever opened here,
      // so nothing "ended": the status line names the real next step.
      endSession("Scan QR or enter 6-digit code",
        "Scan the QR code on the Flitnix desktop, enter the 6-digit connection code, or tap One-Tap Reconnect if previously paired.",
        "Ready to connect");
      initOneTapReconnect();
      return;
    }

    // The token passes the format check; the desktop itself validates it on
    // the first API call (fresh sessions die if they were revoked already).
    startConnectedSession();
  }

  boot();
})();
