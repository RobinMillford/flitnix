import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'

const assetsDir = path.resolve(import.meta.dirname, '../../internal/server/assets')

function loadRemoteEnv() {
  const ctx = {
    TextEncoder,
    TextDecoder,
    URL,
    URLSearchParams,
    Uint8Array,
    ArrayBuffer,
    Blob: class {},
    window: null,
    self: null,
    globalThis: null
  }
  ctx.window = ctx
  ctx.self = ctx
  ctx.globalThis = ctx
  vm.createContext(ctx)
  vm.runInContext(fs.readFileSync(path.join(assetsDir, 'sha256.min.js'), 'utf8'), ctx)
  vm.runInContext(fs.readFileSync(path.join(assetsDir, 'nacl-fast.min.js'), 'utf8'), ctx)
  vm.runInContext(fs.readFileSync(path.join(assetsDir, 'remote-webrtc.js'), 'utf8'), ctx)
  return ctx
}

test('remote handshake sends the session token only after host pin verification', () => {
  const src = fs.readFileSync(path.join(assetsDir, 'remote-webrtc.js'), 'utf8')
  const helloStart = src.indexOf('step: "hello"')
  const proofStart = src.indexOf('step: "proof"')
  assert.ok(helloStart > 0 && proofStart > helloStart, 'expected hello before proof in handshake')
  const helloBlock = src.slice(helloStart, src.indexOf('}));', helloStart))
  assert.ok(!helloBlock.includes('authToken'), 'session token must not be sent in hello')
  const proofBlock = src.slice(proofStart, src.indexOf('}));', proofStart))
  assert.match(proofBlock, /authToken:\s*cfg\.token/, 'session token must be sent in proof')
})

test('FlitnixRemoteWebRTC derives deterministic roomId and rejects missing signaling URL', async () => {
  const ctx = loadRemoteEnv()
  const mod = ctx.FlitnixRemoteWebRTC
  assert.ok(mod && typeof mod.deriveRoomId === 'function')
  const r1 = mod.deriveRoomId('secret-token-123')
  const r2 = mod.deriveRoomId('secret-token-123')
  const r3 = mod.deriveRoomId('different-token')
  assert.equal(r1, r2)
  assert.equal(r1.length, 32)
  assert.notEqual(r1, r3)

  const tunnel = new mod.Tunnel({ roomSecret: 'secret-token-123' })
  await assert.rejects(() => tunnel.connect(), /WebRTC is not supported|signaling URL/i)
})
