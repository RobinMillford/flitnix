/*
 * Flitnix upload transport.
 *
 * Provides streaming upload primitives for the phone and guest pages, executed
 * in a dedicated Web Worker with an identical main-thread XHR fallback.
 *
 *   var stream = FlitnixUpload.streamResumable({
 *     url: "/api/batches/.../items/.../content",
 *     headers: {"Authorization": "Bearer ..."},
 *     file: fileObject,
 *     onProgress: function (loaded, total) { ... }
 *   });
 */
(function (global) {
  "use strict";

  var WORKER_URL = "/static/upload-worker.js";
  var DEFAULT_CHUNK_SIZE = 16 * 1024 * 1024;
  var MAX_POOL_WORKERS = 3;

  var workerPool = [];
  var poolBroken = false;
  var roundRobin = 0;
  var nextId = 1;

  function parseRetryAfterMs(value, now) {
    // Mirrors the Go client's ParseRetryAfter: delta seconds or an HTTP date;
    // malformed, negative and missing values yield 0; huge values clamp to
    // the maximum automatic wait (5 minutes).
    if (value === null || value === undefined) return 0;
    var s = String(value).trim();
    if (!s) return 0;
    var secs = Number(s);
    if (isNaN(secs)) {
      var t = Date.parse(s);
      if (isNaN(t)) return 0;
      secs = (t - (now || Date.now())) / 1000;
    }
    if (!isFinite(secs) || secs < 0) return 0;
    if (secs > 86400) return 300000;
    return Math.round(secs * 1000);
  }

  function workerAvailable() {
    return !poolBroken && typeof Worker !== "undefined";
  }

  function transportError(kind, message, offset) {
    if (kind === "abort") {
      var aborted = new Error("upload aborted");
      aborted.aborted = true;
      aborted.offset = offset;
      return aborted;
    }
    if (kind === "timeout") {
      var timedOut = new Error(message || "Upload timed out.");
      timedOut.timeout = true;
      timedOut.offset = offset;
      return timedOut;
    }
    var failed = new Error(message || "Network error while uploading.");
    failed.network = true;
    failed.offset = offset;
    return failed;
  }

  function failSlotPending(slot) {
    var ids = Object.keys(slot.pending);
    for (var i = 0; i < ids.length; i++) {
      var entry = slot.pending[ids[i]];
      delete slot.pending[ids[i]];
      entry.reject(transportError("network", ""));
    }
  }

  function createPoolSlot() {
    var w = new Worker(WORKER_URL);
    var slot = { worker: w, activeCount: 0, pending: Object.create(null), broken: false };
    w.onmessage = function (ev) {
      var msg = ev.data;
      if (!msg || !msg.uploadId) return;
      var entry = slot.pending[msg.uploadId];
      if (!entry) return;
      if (msg.type === "progress") {
        if (entry.onProgress) entry.onProgress(msg.loaded, msg.total);
        return;
      }
      delete slot.pending[msg.uploadId];
      slot.activeCount = Math.max(0, slot.activeCount - 1);
      if (msg.type === "done") {
        entry.resolve({
          status: msg.status,
          responseText: msg.responseText || "",
          offset: msg.offset,
          retryAfterMs: typeof msg.retryAfterMs === "number" ? msg.retryAfterMs : 0
        });
      } else if (msg.type === "error") {
        entry.reject(transportError(msg.kind, msg.message, msg.offset));
      }
    };
    w.onerror = function () {
      slot.broken = true;
      var idx = workerPool.indexOf(slot);
      if (idx !== -1) workerPool.splice(idx, 1);
      if (workerPool.length === 0) poolBroken = true;
      failSlotPending(slot);
    };
    workerPool.push(slot);
    return slot;
  }

  function pickWorkerSlot() {
    if (workerPool.length === 0) {
      return createPoolSlot();
    }
    var best = null;
    for (var i = 0; i < workerPool.length; i++) {
      var idx = (roundRobin + i) % workerPool.length;
      var candidate = workerPool[idx];
      if (candidate.broken) continue;
      if (!best || candidate.activeCount < best.activeCount) {
        best = candidate;
      }
    }
    if ((!best || best.activeCount > 0) && workerPool.length < MAX_POOL_WORKERS) {
      return createPoolSlot();
    }
    roundRobin = (roundRobin + 1) % Math.max(1, workerPool.length);
    return best || createPoolSlot();
  }

  function runInWorker(type, opts) {
    var slot = pickWorkerSlot();
    var id = nextId++;
    slot.activeCount++;
    var promise = new Promise(function (resolve, reject) {
      slot.pending[id] = { onProgress: opts.onProgress, resolve: resolve, reject: reject };
      slot.worker.postMessage({
        type: type,
        uploadId: id,
        url: opts.url,
        headers: opts.headers || {},
        file: opts.file,
        chunkSize: opts.chunkSize || DEFAULT_CHUNK_SIZE,
        skipInitialHead: Boolean(opts.skipInitialHead)
      });
    });
    return {
      promise: promise,
      abort: function () {
        var entry = slot.pending[id];
        if (!entry) return;
        try {
          slot.worker.postMessage({ type: "abort", uploadId: id });
        } catch (e) {
          delete slot.pending[id];
          slot.activeCount = Math.max(0, slot.activeCount - 1);
          entry.reject(transportError("abort", ""));
        }
      }
    };
  }

  function streamOnMainThread(opts) {
    var xhr = new XMLHttpRequest();
    var promise = new Promise(function (resolve, reject) {
      xhr.upload.onprogress = function (ev) {
        if (!ev.lengthComputable) return;
        if (opts.onProgress) opts.onProgress(ev.loaded, ev.total);
      };
      xhr.onload = function () {
        resolve({ status: xhr.status, responseText: xhr.responseText || "" });
      };
      xhr.onerror = function () { reject(transportError("network", "")); };
      xhr.ontimeout = function () { reject(transportError("timeout", "")); };
      xhr.onabort = function () { reject(transportError("abort", "")); };

      try {
        xhr.open("PUT", opts.url);
        var headers = opts.headers || {};
        for (var name in headers) {
          if (Object.prototype.hasOwnProperty.call(headers, name)) {
            xhr.setRequestHeader(name, headers[name]);
          }
        }
        xhr.send(opts.file);
      } catch (err) {
        reject(transportError("network", (err && err.message) || ""));
      }
    });
    return {
      promise: promise,
      abort: function () {
        try { xhr.abort(); } catch (e) {}
      }
    };
  }

  function streamResumableOnMainThread(opts) {
    var file = opts.file;
    var total = file ? file.size : 0;
    var chunkSize = opts.chunkSize || DEFAULT_CHUNK_SIZE;
    var offset = 0;
    var mismatchRetries = 0;
    var currentXhr = null;
    var aborted = false;

    function applyHeaders(xhr, extra) {
      var headers = opts.headers || {};
      for (var name in headers) {
        if (Object.prototype.hasOwnProperty.call(headers, name)) {
          xhr.setRequestHeader(name, headers[name]);
        }
      }
      if (extra) {
        for (var k in extra) {
          if (Object.prototype.hasOwnProperty.call(extra, k)) {
            xhr.setRequestHeader(k, extra[k]);
          }
        }
      }
    }

    var promise = new Promise(function (resolve, reject) {
      function queryHead() {
        if (aborted) { reject(transportError("abort", "", offset)); return; }
        var xhr = new XMLHttpRequest();
        currentXhr = xhr;
        xhr.onload = function () {
          if (aborted) { reject(transportError("abort", "", offset)); return; }
          if (xhr.status === 200) {
            var srvOff = parseInt(xhr.getResponseHeader("Upload-Offset") || "0", 10);
            if (!isNaN(srvOff) && srvOff >= 0 && srvOff <= total) offset = srvOff;
            var srvChunk = parseInt(xhr.getResponseHeader("Upload-Chunk-Size") || "0", 10);
            if (!isNaN(srvChunk) && srvChunk > 0) chunkSize = srvChunk;
            var upState = xhr.getResponseHeader("X-Upload-State") || "";
            if (upState === "completed" || (total > 0 && offset === total)) {
              if (opts.onProgress) opts.onProgress(total, total);
              resolve({ status: 200, responseText: JSON.stringify({ written: total }), offset: total });
              return;
            }
            if (opts.onProgress) opts.onProgress(offset, total);
            sendNextChunk();
            return;
          }
          if (xhr.status === 404 || xhr.status === 405) {
            var fallback = streamOnMainThread(opts);
            currentXhr = { abort: fallback.abort };
            fallback.promise.then(resolve, reject);
            return;
          }
          resolve({
            status: xhr.status,
            responseText: xhr.responseText || "",
            offset: offset,
            retryAfterMs: parseRetryAfterMs(xhr.getResponseHeader("Retry-After"))
          });
        };
        xhr.onerror = function () { reject(transportError("network", "", offset)); };
        xhr.ontimeout = function () { reject(transportError("timeout", "", offset)); };
        xhr.onabort = function () { reject(transportError("abort", "", offset)); };
        try {
          xhr.open("HEAD", opts.url);
          applyHeaders(xhr, null);
          xhr.send();
        } catch (err) {
          reject(transportError("network", (err && err.message) || "", offset));
        }
      }

      function sendNextChunk() {
        if (aborted) { reject(transportError("abort", "", offset)); return; }
        var end = total === 0 ? 0 : Math.min(total, offset + chunkSize);
        var slice = total === 0 ? new Blob([]) : file.slice(offset, end);
        var xhr = new XMLHttpRequest();
        currentXhr = xhr;
        xhr.upload.onprogress = function (e) {
          if (!e.lengthComputable) return;
          if (opts.onProgress) opts.onProgress(Math.min(total, offset + e.loaded), total);
        };
        xhr.onload = function () {
          if (aborted) { reject(transportError("abort", "", offset)); return; }
          if (xhr.status === 204) {
            var srvOff = parseInt(xhr.getResponseHeader("Upload-Offset") || "", 10);
            offset = (!isNaN(srvOff) && srvOff >= 0) ? srvOff : end;
            if (opts.onProgress) opts.onProgress(offset, total);
            mismatchRetries = 0;
            if (offset < total) sendNextChunk();
            else resolve({ status: 200, responseText: xhr.responseText || "", offset: total });
            return;
          }
          if (xhr.status === 200) {
            offset = total;
            if (opts.onProgress) opts.onProgress(total, total);
            resolve({ status: 200, responseText: xhr.responseText || "", offset: total });
            return;
          }
          if (xhr.status === 404 || xhr.status === 405) {
            var fallback = streamOnMainThread(opts);
            currentXhr = { abort: fallback.abort };
            fallback.promise.then(resolve, reject);
            return;
          }
          if (xhr.status === 409) {
            var parsed = null;
            try { parsed = JSON.parse(xhr.responseText || "{}"); } catch (e) {}
            if (parsed && parsed.code === "offset_mismatch" && mismatchRetries < 3) {
              mismatchRetries += 1;
              var expected = parseInt(xhr.getResponseHeader("Upload-Offset") || String(parsed.expectedOffset || ""), 10);
              if (!isNaN(expected) && expected >= 0 && expected <= total) {
                offset = expected;
                if (opts.onProgress) opts.onProgress(offset, total);
                if (offset === total && total > 0) {
                  resolve({ status: 200, responseText: JSON.stringify({ written: total }), offset: total });
                } else {
                  sendNextChunk();
                }
                return;
              }
            }
          }
          var hdrOff = parseInt(xhr.getResponseHeader("Upload-Offset") || "", 10);
          if (!isNaN(hdrOff) && hdrOff >= 0 && hdrOff <= total) offset = hdrOff;
          resolve({
            status: xhr.status,
            responseText: xhr.responseText || "",
            offset: offset,
            retryAfterMs: parseRetryAfterMs(xhr.getResponseHeader("Retry-After"))
          });
        };
        xhr.onerror = function () { reject(transportError("network", "", offset)); };
        xhr.ontimeout = function () { reject(transportError("timeout", "", offset)); };
        xhr.onabort = function () { reject(transportError("abort", "", offset)); };
        try {
          xhr.open("PATCH", opts.url);
          applyHeaders(xhr, {
            "Content-Type": "application/offset+octet-stream",
            "Upload-Offset": String(offset)
          });
          xhr.send(slice);
        } catch (err) {
          reject(transportError("network", (err && err.message) || "", offset));
        }
      }

      if (opts.skipInitialHead) {
        sendNextChunk();
      } else {
        queryHead();
      }
    });

    return {
      promise: promise,
      abort: function () {
        aborted = true;
        if (currentXhr) {
          try { currentXhr.abort(); } catch (e) {}
        }
      }
    };
  }

  function streamViaRemoteTunnel(opts, tunnel) {
    var aborted = false;
    var file = opts.file;
    var total = file ? file.size : 0;
    var chunkSize = 1024 * 1024;
    var offset = 0;

    var promise = new Promise(function (resolve, reject) {
      function sendChunks() {
        if (aborted) { reject(transportError("abort", "", offset)); return; }
        var end = total === 0 ? 0 : Math.min(total, offset + chunkSize);
        var slice = total === 0 ? new Blob([]) : file.slice(offset, end);
        var headers = Object.assign({}, opts.headers || {}, {
          "Content-Type": "application/offset+octet-stream",
          "Upload-Offset": String(offset)
        });
        tunnel.tunnelFetch(opts.url, { method: "PATCH", headers: headers, body: slice }).then(function (resp) {
          if (aborted) { reject(transportError("abort", "", offset)); return; }
          if (resp.status === 204 || resp.status === 200) {
            var srvOff = parseInt((resp.headers && resp.headers.get("Upload-Offset")) || "", 10);
            offset = (resp.status === 200) ? total : ((!isNaN(srvOff) && srvOff >= 0) ? srvOff : end);
            if (opts.onProgress) opts.onProgress(offset, total);
            if (offset < total) {
              sendChunks();
            } else {
              resp.text().then(function (txt) {
                resolve({ status: 200, responseText: txt || "", offset: total });
              });
            }
            return;
          }
          resp.text().then(function (txt) {
            resolve({
              status: resp.status,
              responseText: txt || "",
              offset: offset,
              retryAfterMs: parseRetryAfterMs(resp.headers && resp.headers.get("Retry-After"))
            });
          });
        }).catch(function (err) {
          reject(transportError("network", (err && err.message) || "", offset));
        });
      }

      if (opts.skipInitialHead) {
        sendChunks();
        return;
      }
      tunnel.tunnelFetch(opts.url, { method: "HEAD", headers: opts.headers || {} }).then(function (resp) {
        if (aborted) { reject(transportError("abort", "", offset)); return; }
        if (resp.status === 200) {
          var srvOff = parseInt((resp.headers && resp.headers.get("Upload-Offset")) || "0", 10);
          if (!isNaN(srvOff) && srvOff >= 0 && srvOff <= total) offset = srvOff;
          if (total > 0 && offset === total) {
            if (opts.onProgress) opts.onProgress(total, total);
            resolve({ status: 200, responseText: JSON.stringify({ written: total }), offset: total });
            return;
          }
          if (opts.onProgress) opts.onProgress(offset, total);
          sendChunks();
          return;
        }
        resp.text().then(function (txt) {
          resolve({ status: resp.status, responseText: txt || "", offset: offset });
        });
      }).catch(function (err) {
        reject(transportError("network", (err && err.message) || "", offset));
      });
    });

    return {
      promise: promise,
      abort: function () { aborted = true; }
    };
  }

  function stream(opts) {
    if (global.FlitnixRemoteTunnel && global.FlitnixRemoteTunnel.connected) {
      return streamViaRemoteTunnel(opts, global.FlitnixRemoteTunnel);
    }
    if (workerAvailable()) {
      try {
        return runInWorker("start", opts);
      } catch (err) {
        poolBroken = true;
      }
    }
    return streamOnMainThread(opts);
  }

  function streamResumable(opts) {
    if (global.FlitnixRemoteTunnel && global.FlitnixRemoteTunnel.connected) {
      return streamViaRemoteTunnel(opts, global.FlitnixRemoteTunnel);
    }
    if (workerAvailable()) {
      try {
        return runInWorker("startResumable", opts);
      } catch (err) {
        poolBroken = true;
      }
    }
    return streamResumableOnMainThread(opts);
  }

  global.FlitnixUpload = {
    stream: stream,
    streamResumable: streamResumable,
    parseRetryAfterMs: parseRetryAfterMs,
    poolSize: function () { return workerPool.length; },
    maxPoolSize: MAX_POOL_WORKERS
  };
})(typeof self !== "undefined" ? self : this);
