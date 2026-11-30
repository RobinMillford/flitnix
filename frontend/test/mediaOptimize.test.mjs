import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'

const assetsDir = path.resolve(import.meta.dirname, '../../internal/server/assets')

function loadMediaOptimize() {
  const ctx = {
    window: null,
    self: null,
    globalThis: null
  }
  ctx.window = ctx
  ctx.self = ctx
  ctx.globalThis = ctx
  vm.createContext(ctx)
  vm.runInContext(fs.readFileSync(path.join(assetsDir, 'media-optimize.js'), 'utf8'), ctx)
  return ctx.FlitnixMediaOptimize
}

test('FlitnixMediaOptimize keeps original as strict default and warns on lossy presets', async () => {
  const mod = loadMediaOptimize()
  assert.equal(mod.normalizePreset(''), 'original')
  assert.equal(mod.normalizePreset('invalid'), 'original')
  assert.equal(mod.describePreset('original').qualityWarning, '')

  const resizeDesc = mod.describePreset('resize_1920')
  assert.match(resizeDesc.outputFormat, /JPEG/)
  assert.match(resizeDesc.metadataWarning, /EXIF/i)
  assert.match(resizeDesc.videoNote, /Original Quality/i)

  const fakeFile = { name: 'clip.mp4', size: 1024, type: 'video/mp4' }
  const prepOrig = await mod.prepareFiles([fakeFile], 'original')
  assert.equal(prepOrig.files[0], fakeFile)
  assert.equal(prepOrig.convertedCount, 0)

  const prepVid = await mod.prepareFiles([fakeFile], 'smaller_jpeg')
  assert.equal(prepVid.files[0], fakeFile)
  assert.equal(prepVid.convertedCount, 0)
  assert.ok(prepVid.notes[0].includes('Original Quality'))
})
