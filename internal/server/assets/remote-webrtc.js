/* Flitnix WebRTC Remote Fallback Transport
 *
 * Strictly opt-in fallback used ONLY when LAN HTTP is unreachable (e.g. Wi-Fi
 * AP/Client Isolation or different network) and explicit signaling config is
 * supplied by the user/session. Never selects third-party STUN/TURN relays.
 */
(function (root) {
  "use strict";

  var DATA_CHANNEL_LABEL = "flitnix-transfer-v1";
  var FRAME_REQ_START = 1;
  var FRAME_REQ_BODY = 2;
  var FRAME_REQ_END = 3;
  var FRAME_RESP_START = 4;
  var FRAME_RESP_BODY = 5;
  var FRAME_RESP_END = 6;
  var FRAME_STREAM_RESET = 7;

  var MAX_CHUNK_SIZE = 24 * 1024;
  var HIGH_WATER_BYTES = 512 * 1024;

  var TRANSCRIPT_TAG = "flitnix-sas-v1\0";
  var EXPAND_INFO_TAG = "flitnix-sas-expand-v1\0";
  var HOST_PROOF_TAG = "flitnix-host-proof-v1\0";
  var CLIENT_PROOF_TAG = "flitnix-client-proof-v1\0";
  var E2E_EXPAND_TAG = "flitnix-remote-e2e-v1\0";
  var REJECTION_THRESHOLD = 4294000000;

  function getNacl() {
    if (root.nacl) return root.nacl;
    throw new Error("nacl library unavailable");
  }

  function getSha256() {
    if (root.sha256) return root.sha256;
    throw new Error("sha256 library unavailable");
  }

  function utf8Bytes(str) {
    return new TextEncoder().encode(str || "");
  }

  function bytesToUtf8(bytes) {
    return new TextDecoder().decode(bytes);
  }

  function bytesToHex(bytes) {
    var out = "";
    for (var i = 0; i < bytes.length; i++) {
      var h = (bytes[i] & 0xff).toString(16);
      out += h.length === 1 ? "0" + h : h;
    }
    return out;
  }

  function hexToBytes(hex) {
    var clean = String(hex || "").trim();
    if (clean.length % 2 !== 0 || !/^[0-9a-fA-F]*$/.test(clean)) {
      throw new Error("invalid hex string");
    }
    var out = new Uint8Array(clean.length / 2);
    for (var i = 0; i < out.length; i++) {
      out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16);
    }
    return out;
  }

  function concatBytes() {
    var total = 0;
    for (var i = 0; i < arguments.length; i++) total += arguments[i].length;
    var out = new Uint8Array(total);
    var offset = 0;
    for (var j = 0; j < arguments.length; j++) {
      out.set(arguments[j], offset);
      offset += arguments[j].length;
    }
    return out;
  }

  function sha256Bytes(bytes) {
    return new Uint8Array(getSha256().array(bytes));
  }

  function hmacSha256Bytes(key, msg) {
    return new Uint8Array(getSha256().hmac.array(key, msg));
  }

  function extractSDPFingerprint(sdp) {
    var m = /a=fingerprint:\s*sha-256\s+([0-9a-fA-F:]+)/i.exec(sdp || "");
    if (!m) return "";
    return m[1].replace(/:/g, "").toLowerCase();
  }

  function toWebSocketURL(baseUrl, roomId) {
    var u = new URL(baseUrl);
    if (u.protocol === "http:") u.protocol = "ws:";
    else if (u.protocol === "https:") u.protocol = "wss:";
    else if (u.protocol !== "ws:" && u.protocol !== "wss:") {
      throw new Error("invalid signaling protocol");
    }
    if (!u.pathname || u.pathname === "/") u.pathname = "/ws";
    u.searchParams.set("roomId", roomId);
    return u.toString();
  }

  function deriveRoomId(secret) {
    var sum = sha256Bytes(utf8Bytes("flitnix-signal-room-v1\0" + secret));
    return bytesToHex(sum.slice(0, 16));
  }

  function signEnvelope(kp, roomId, roomSecret, type, payloadObj) {
    var payload = typeof payloadObj === "string" ? payloadObj : JSON.stringify(payloadObj || {});
    var ts = Math.floor(Date.now() / 1000);
    var nonce = bytesToHex(getNacl().randomBytes(16));
    var senderPubHex = bytesToHex(kp.publicKey);
    var senderId = bytesToHex(sha256Bytes(kp.publicKey));
    var pHash = bytesToHex(sha256Bytes(utf8Bytes(payload)));
    var canonStr = "flitnix-signal-v1:" + roomId + ":" + type + ":" + senderId + ":" + senderPubHex + ":" + ts + ":" + nonce + ":" + pHash;
    var canonBytes = utf8Bytes(canonStr);
    var sig = bytesToHex(getNacl().sign.detached(canonBytes, kp.secretKey));
    var env = {
      roomId: roomId,
      senderId: senderId,
      senderPubKey: senderPubHex,
      timestamp: ts,
      nonce: nonce,
      type: type,
      payload: payload,
      signature: sig
    };
    if (roomSecret) {
      env.roomHmac = bytesToHex(hmacSha256Bytes(utf8Bytes(roomSecret), canonBytes));
    }
    return env;
  }

  function deriveSAS(kShared, nh, tHash) {
    var prk = hmacSha256Bytes(nh, kShared);
    var info = concatBytes(utf8Bytes(EXPAND_INFO_TAG), tHash);
    var okm = hmacSha256Bytes(prk, concatBytes(info, new Uint8Array([1])));
    for (var i = 0; i < 8; i++) {
      var off = i * 4;
      var val = ((okm[off] << 24) | (okm[off + 1] << 16) | (okm[off + 2] << 8) | okm[off + 3]) >>> 0;
      if (val < REJECTION_THRESHOLD) {
        var num = val % 1000000;
        var s = String(num);
        while (s.length < 6) s = "0" + s;
        return s.slice(0, 3) + "-" + s.slice(3);
      }
    }
    throw new Error("SAS derivation failed");
  }

  function buildNonce(role4, seq) {
    var nonce = new Uint8Array(24);
    nonce[0] = role4.charCodeAt(0);
    nonce[1] = role4.charCodeAt(1);
    nonce[2] = role4.charCodeAt(2);
    nonce[3] = role4.charCodeAt(3);
    var hi = Math.floor(seq / 4294967296);
    var lo = seq >>> 0;
    nonce[4] = (hi >>> 24) & 0xff;
    nonce[5] = (hi >>> 16) & 0xff;
    nonce[6] = (hi >>> 8) & 0xff;
    nonce[7] = hi & 0xff;
    nonce[8] = (lo >>> 24) & 0xff;
    nonce[9] = (lo >>> 16) & 0xff;
    nonce[10] = (lo >>> 8) & 0xff;
    nonce[11] = lo & 0xff;
    return nonce;
  }

  function readUint64BE(buf, offset) {
    var hi = ((buf[offset] << 24) | (buf[offset + 1] << 16) | (buf[offset + 2] << 8) | buf[offset + 3]) >>> 0;
    var lo = ((buf[offset + 4] << 24) | (buf[offset + 5] << 16) | (buf[offset + 6] << 8) | buf[offset + 7]) >>> 0;
    return hi * 4294967296 + lo;
  }

  function writeUint64BE(buf, offset, val) {
    var hi = Math.floor(val / 4294967296);
    var lo = val >>> 0;
    buf[offset] = (hi >>> 24) & 0xff;
    buf[offset + 1] = (hi >>> 16) & 0xff;
    buf[offset + 2] = (hi >>> 8) & 0xff;
    buf[offset + 3] = hi & 0xff;
    buf[offset + 4] = (lo >>> 24) & 0xff;
    buf[offset + 5] = (lo >>> 16) & 0xff;
    buf[offset + 6] = (lo >>> 8) & 0xff;
    buf[offset + 7] = lo & 0xff;
  }

  function RemoteWebRTCTunnel(opts) {
    this.opts = opts || {};
    this.connected = false;
    this.sasCode = "";
    this.remoteHostId = "";
    this.pc = null;
    this.dc = null;
    this.ws = null;
    this.e2eKey = null;
    this.sendSeq = 0;
    this.maxRecvSeq = 0;
    this.nextStreamId = 1;
    this.streams = {};
    this.closed = false;
  }

  RemoteWebRTCTunnel.prototype.connect = function () {
    var self = this;
    return new Promise(function (resolve, reject) {
      if (typeof RTCPeerConnection === "undefined") {
        reject(new Error("WebRTC is not supported in this browser."));
        return;
      }
      var cfg = self.opts;
      if (!cfg.signalingUrl || !cfg.roomSecret) {
        reject(new Error("Remote signaling URL and session token are required."));
        return;
      }
      var roomId = cfg.roomId || deriveRoomId(cfg.roomSecret);
      var wsUrl;
      try {
        wsUrl = toWebSocketURL(cfg.signalingUrl, roomId);
      } catch (e) {
        reject(e);
        return;
      }

      var iceServers = [];
      if (cfg.stunUrls && cfg.stunUrls.length > 0) {
        iceServers.push({ urls: cfg.stunUrls });
      }
      if (cfg.turnUrls && cfg.turnUrls.length > 0) {
        var tSrv = { urls: cfg.turnUrls };
        if (cfg.turnUsername) {
          tSrv.username = cfg.turnUsername;
          tSrv.credential = cfg.turnCredential || "";
        }
        iceServers.push(tSrv);
      }

      var kp = getNacl().sign.keyPair();
      var selfId = bytesToHex(sha256Bytes(kp.publicKey));
      var pc = new RTCPeerConnection({ iceServers: iceServers });
      var dc = pc.createDataChannel(DATA_CHANNEL_LABEL, { ordered: true });
      // Negotiate the relay token as a subprotocol so it never appears in a
      // URL (and therefore in proxy/access logs) when the relay requires auth.
      var wsProtocols = cfg.relayToken ? ["flitnix-token-" + cfg.relayToken] : [];
      var ws = wsProtocols.length ? new WebSocket(wsUrl, wsProtocols) : new WebSocket(wsUrl);
      self.pc = pc;
      self.dc = dc;
      self.ws = ws;

      var localDTLS = "";
      var remoteDTLS = "";
      var pendingICE = [];
      var remoteSet = false;
      var settled = false;
      var hsQueue = [];
      var hsWaiter = null;

      function fail(err) {
        if (settled) return;
        settled = true;
        self.close();
        reject(err instanceof Error ? err : new Error(String(err)));
      }

      function nextHS() {
        return new Promise(function (res, rej) {
          if (hsQueue.length > 0) {
            res(hsQueue.shift());
            return;
          }
          hsWaiter = { res: res, rej: rej };
        });
      }

      dc.binaryType = "arraybuffer";
      dc.bufferedAmountLowThreshold = 128 * 1024;

      pc.onicecandidate = function (ev) {
        if (ev.candidate && ws.readyState === 1) {
          ws.send(JSON.stringify(signEnvelope(kp, roomId, cfg.roomSecret, "candidate", ev.candidate.toJSON())));
        }
      };

      pc.onconnectionstatechange = function () {
        if (pc.connectionState === "failed" || pc.connectionState === "closed") {
          fail(new Error("WebRTC connection " + pc.connectionState));
        }
      };

      ws.onerror = function () {
        fail(new Error("Signaling relay connection failed."));
      };

      ws.onmessage = function (ev) {
        var env;
        try { env = JSON.parse(ev.data); } catch (_) { return; }
        if (!env || env.senderId === selfId) return;
        if (env.type === "answer") {
          var ans;
          try { ans = JSON.parse(env.payload); } catch (_) { return; }
          remoteDTLS = extractSDPFingerprint(ans.sdp);
          pc.setRemoteDescription(ans).then(function () {
            remoteSet = true;
            for (var i = 0; i < pendingICE.length; i++) {
              pc.addIceCandidate(pendingICE[i]).catch(function () {});
            }
            pendingICE = [];
          }).catch(fail);
        } else if (env.type === "candidate") {
          var cand;
          try { cand = JSON.parse(env.payload); } catch (_) { return; }
          if (!remoteSet) pendingICE.push(cand);
          else pc.addIceCandidate(cand).catch(function () {});
        } else if (env.type === "bye") {
          fail(new Error("Host closed remote session."));
        }
      };

      ws.onopen = function () {
        pc.createOffer().then(function (offer) {
          localDTLS = extractSDPFingerprint(offer.sdp);
          return pc.setLocalDescription(offer).then(function () {
            ws.send(JSON.stringify(signEnvelope(kp, roomId, cfg.roomSecret, "offer", offer)));
          });
        }).catch(fail);
      };

      dc.onmessage = function (ev) {
        if (!self.e2eKey) {
          var msg;
          try { msg = JSON.parse(typeof ev.data === "string" ? ev.data : bytesToUtf8(new Uint8Array(ev.data))); } catch (_) { return; }
          if (msg.step === "reject") {
            fail(new Error(msg.reason || "Host rejected remote peer."));
            return;
          }
          if (hsWaiter) {
            var w = hsWaiter;
            hsWaiter = null;
            w.res(msg);
          } else {
            hsQueue.push(msg);
          }
          return;
        }
        var raw = new Uint8Array(ev.data);
        if (raw.length < 8 + getNacl().secretbox.overheadLength) {
          self.close();
          return;
        }
        var seq = readUint64BE(raw, 0);
        if (seq <= self.maxRecvSeq) {
          self.close();
          return;
        }
        var nonce = buildNonce("HOST", seq);
        var pt = getNacl().secretbox.open(raw.slice(8), nonce, self.e2eKey);
        if (!pt) {
          self.close();
          return;
        }
        self.maxRecvSeq = seq;
        self._handleFrame(pt);
      };

      dc.onclose = function () {
        self.connected = false;
        self._failAllStreams(new Error("Remote WebRTC channel closed"));
      };

      dc.onopen = function () {
        var eph = getNacl().box.keyPair();
        var salt = getNacl().randomBytes(16);
        var commit = sha256Bytes(concatBytes(eph.publicKey, salt));
        var peerIdBytes = sha256Bytes(kp.publicKey);

        dc.send(JSON.stringify({
          step: "hello",
          identityId: selfId,
          publicKeyHex: bytesToHex(kp.publicKey),
          deviceName: cfg.deviceName || "Mobile Browser",
          commitHex: bytesToHex(commit),
          dtlsFingerprint: localDTLS
        }));

        nextHS().then(function (hostHello) {
          if (hostHello.step !== "hello") throw new Error("Handshake hello failed");
          var hostPub = hexToBytes(hostHello.publicKeyHex);
          var hostIdBytes = sha256Bytes(hostPub);
          var hostIdHex = bytesToHex(hostIdBytes);
          if (cfg.hostId && hostIdHex.toLowerCase() !== cfg.hostId.toLowerCase()) {
            throw new Error("Host identity mismatch");
          }
          if (cfg.hostPubHex && hostHello.publicKeyHex.toLowerCase() !== cfg.hostPubHex.toLowerCase()) {
            throw new Error("Host public key mismatch");
          }
          var hostCommit = hexToBytes(hostHello.commitHex);
          var nh = hexToBytes(hostHello.nonceNhHex);

          dc.send(JSON.stringify({
            step: "reveal",
            ephemeralPubHex: bytesToHex(eph.publicKey),
            saltHex: bytesToHex(salt)
          }));

          return nextHS().then(function (hostReveal) {
            if (hostReveal.step !== "reveal") throw new Error("Handshake reveal failed");
            var hostEph = hexToBytes(hostReveal.ephemeralPubHex);
            var hostSalt = hexToBytes(hostReveal.saltHex);
            var check = sha256Bytes(concatBytes(hostEph, hostSalt));
            if (bytesToHex(check) !== bytesToHex(hostCommit)) {
              throw new Error("Host commitment verification failed");
            }
            var kShared = getNacl().scalarMult(eph.secretKey, hostEph);
            var bindMsg = concatBytes(
              utf8Bytes("flitnix-remote-bind-v1\0" + roomId + "\0" + cfg.roomSecret + "\0" + remoteDTLS + "\0" + localDTLS)
            );
            var roomBind = sha256Bytes(bindMsg);
            var transcript = concatBytes(
              utf8Bytes(TRANSCRIPT_TAG),
              hostIdBytes, peerIdBytes, commit, hostCommit, eph.publicKey, hostEph, nh, roomBind
            );
            var tHash = sha256Bytes(transcript);
            var sas = deriveSAS(kShared, nh, tHash);

            // Disclose the session token only after the host's Ed25519 public
            // key was checked against the QR pin above. A relay that does not
            // know the pinned key cannot harvest the token by forging hello.
            if (cfg.token && !cfg.hostPubHex && !cfg.hostId) {
              throw new Error("Host identity pin is required before sending a session token over a relay. Use the full QR link (it includes the host identity) instead of a bare signaling URL and token.");
            }
            var clientProof = bytesToHex(getNacl().sign.detached(concatBytes(utf8Bytes(CLIENT_PROOF_TAG), tHash), kp.secretKey));
            dc.send(JSON.stringify({
              step: "proof",
              proofSigHex: clientProof,
              authToken: cfg.token || ""
            }));

            return nextHS().then(function (hostProof) {
              if (hostProof.step !== "proof") throw new Error("Handshake proof failed");
              var sig = hexToBytes(hostProof.proofSigHex);
              if (!getNacl().sign.detached.verify(concatBytes(utf8Bytes(HOST_PROOF_TAG), tHash), sig, hostPub)) {
                throw new Error("Host signature verification failed");
              }
              self.e2eKey = hmacSha256Bytes(kShared, concatBytes(utf8Bytes(E2E_EXPAND_TAG), tHash));
              self.sasCode = sas;
              self.remoteHostId = hostIdHex;
              self.connected = true;
              settled = true;
              resolve({ sasCode: sas, hostId: hostIdHex });
            });
          });
        }).catch(fail);
      };
    });
  };

  RemoteWebRTCTunnel.prototype._sendFrame = function (ftype, streamId, payloadBytes) {
    var self = this;
    return new Promise(function (resolve, reject) {
      if (!self.connected || !self.dc || self.dc.readyState !== "open") {
        reject(new Error("WebRTC DataChannel is not open"));
        return;
      }
      function doSend() {
        if (!self.connected || !self.dc || self.dc.readyState !== "open") {
          reject(new Error("WebRTC DataChannel closed"));
          return;
        }
        var p = payloadBytes || new Uint8Array(0);
        var plain = new Uint8Array(5 + p.length);
        plain[0] = ftype;
        plain[1] = (streamId >>> 24) & 0xff;
        plain[2] = (streamId >>> 16) & 0xff;
        plain[3] = (streamId >>> 8) & 0xff;
        plain[4] = streamId & 0xff;
        plain.set(p, 5);

        self.sendSeq += 1;
        var seq = self.sendSeq;
        var nonce = buildNonce("PEER", seq);
        var box = getNacl().secretbox(plain, nonce, self.e2eKey);
        var out = new Uint8Array(8 + box.length);
        writeUint64BE(out, 0, seq);
        out.set(box, 8);
        self.dc.send(out);
        resolve();
      }

      function waitForBufferDrain() {
        if (!self.connected || !self.dc || self.dc.readyState !== "open") {
          reject(new Error("WebRTC DataChannel closed"));
          return;
        }
        if (self.dc.bufferedAmount < HIGH_WATER_BYTES) {
          doSend();
          return;
        }
        var timer = setTimeout(function () {
          self.dc.onbufferedamountlow = null;
          waitForBufferDrain();
        }, 40);
        self.dc.onbufferedamountlow = function () {
          clearTimeout(timer);
          self.dc.onbufferedamountlow = null;
          waitForBufferDrain();
        };
      }

      if (self.dc.bufferedAmount >= HIGH_WATER_BYTES) {
        waitForBufferDrain();
      } else {
        doSend();
      }
    });
  };

  RemoteWebRTCTunnel.prototype._handleFrame = function (plain) {
    if (plain.length < 5) return;
    var ftype = plain[0];
    var streamId = ((plain[1] << 24) | (plain[2] << 16) | (plain[3] << 8) | plain[4]) >>> 0;
    var payload = plain.slice(5);
    var st = this.streams[streamId];
    if (!st) return;

    if (ftype === FRAME_RESP_START) {
      var meta = JSON.parse(bytesToUtf8(payload));
      st.status = meta.status || 200;
      st.headers = meta.headers || {};
      st.chunks = [];
    } else if (ftype === FRAME_RESP_BODY) {
      if (payload.length > 0) st.chunks.push(payload);
    } else if (ftype === FRAME_RESP_END) {
      delete this.streams[streamId];
      var merged = concatBytes.apply(null, st.chunks || []);
      var expectedCL = null;
      var hdrKeys = Object.keys(st.headers || {});
      for (var hi = 0; hi < hdrKeys.length; hi++) {
        if (hdrKeys[hi].toLowerCase() === "content-length" && st.headers[hdrKeys[hi]].length > 0) {
          var parsedCL = parseInt(st.headers[hdrKeys[hi]][0], 10);
          if (isFinite(parsedCL) && parsedCL >= 0) expectedCL = parsedCL;
          break;
        }
      }
      if (expectedCL !== null && merged.length !== expectedCL) {
        st.reject(new Error("Incomplete remote transfer: received " + merged.length + " of " + expectedCL + " bytes"));
        return;
      }
      st.resolve({
        status: st.status || 200,
        ok: (st.status || 200) >= 200 && (st.status || 200) < 300,
        headers: {
          get: function (k) {
            var target = String(k || "").toLowerCase();
            var keys = Object.keys(st.headers || {});
            for (var i = 0; i < keys.length; i++) {
              if (keys[i].toLowerCase() === target && st.headers[keys[i]].length > 0) {
                return st.headers[keys[i]][0];
              }
            }
            return null;
          }
        },
        arrayBuffer: function () { return Promise.resolve(merged.buffer); },
        blob: function () { return Promise.resolve(new Blob([merged])); },
        text: function () { return Promise.resolve(bytesToUtf8(merged)); },
        json: function () {
          return Promise.resolve().then(function () {
            var s = bytesToUtf8(merged);
            return s ? JSON.parse(s) : null;
          });
        }
      });
    } else if (ftype === FRAME_STREAM_RESET) {
      delete this.streams[streamId];
      st.reject(new Error(bytesToUtf8(payload) || "Remote stream reset"));
    }
  };

  RemoteWebRTCTunnel.prototype._failAllStreams = function (err) {
    var ids = Object.keys(this.streams);
    for (var i = 0; i < ids.length; i++) {
      this.streams[ids[i]].reject(err);
      delete this.streams[ids[i]];
    }
  };

  RemoteWebRTCTunnel.prototype.tunnelFetch = function (path, opts) {
    var self = this;
    var o = opts || {};
    var streamId = self.nextStreamId++;
    var headersMap = {};
    if (o.headers) {
      Object.keys(o.headers).forEach(function (k) {
        headersMap[k] = [String(o.headers[k])];
      });
    }

    var bodyPromise;
    var hasBody = false;
    if (o.body !== undefined && o.body !== null) {
      hasBody = true;
      if (typeof o.body === "string") {
        bodyPromise = Promise.resolve(utf8Bytes(o.body));
      } else if (o.body instanceof Uint8Array) {
        bodyPromise = Promise.resolve(o.body);
      } else if (o.body instanceof ArrayBuffer) {
        bodyPromise = Promise.resolve(new Uint8Array(o.body));
      } else if (typeof o.body.arrayBuffer === "function") {
        bodyPromise = o.body.arrayBuffer().then(function (ab) { return new Uint8Array(ab); });
      } else {
        bodyPromise = Promise.resolve(utf8Bytes(String(o.body)));
      }
    } else {
      bodyPromise = Promise.resolve(null);
    }

    return new Promise(function (resolve, reject) {
      self.streams[streamId] = { resolve: resolve, reject: reject };
      var startPayload = utf8Bytes(JSON.stringify({
        method: o.method || "GET",
        path: path,
        headers: headersMap,
        hasBody: hasBody
      }));
      self._sendFrame(FRAME_REQ_START, streamId, startPayload).then(function () {
        if (!hasBody) return;
        return bodyPromise.then(function (bytes) {
          var offset = 0;
          function nextChunk() {
            if (offset >= bytes.length) {
              return self._sendFrame(FRAME_REQ_END, streamId, null);
            }
            var end = Math.min(bytes.length, offset + MAX_CHUNK_SIZE);
            var slice = bytes.slice(offset, end);
            offset = end;
            return self._sendFrame(FRAME_REQ_BODY, streamId, slice).then(nextChunk);
          }
          return nextChunk();
        });
      }).catch(function (err) {
        delete self.streams[streamId];
        reject(err);
      });
    });
  };

  RemoteWebRTCTunnel.prototype.close = function () {
    this.closed = true;
    this.connected = false;
    this._failAllStreams(new Error("Remote WebRTC tunnel closed"));
    try { if (this.dc) this.dc.close(); } catch (_) {}
    try { if (this.pc) this.pc.close(); } catch (_) {}
    try { if (this.ws) this.ws.close(); } catch (_) {}
  };

  root.FlitnixRemoteWebRTC = {
    Tunnel: RemoteWebRTCTunnel,
    deriveRoomId: deriveRoomId
  };
})(typeof window !== "undefined" ? window : globalThis);
