<script lang="ts">
  import type { main, netenv, transfer, devices, session, clipboard, media } from '../../wailsjs/go/models'
  import {
    GetSharedFilePreview, GetUploadThumbnail, GetPendingItemThumbnail,
    GetMediaCapabilities, PickMediaFilesForOptimization, EstimateMediaOptimization, ShareFilesWithOptimization
  } from '../../wailsjs/go/main/App.js'
  import { formatBytes, percent, speed, calcEta, fmtTime, openExternalURL } from '../utils'
  import ProgressBar from '../components/ProgressBar.svelte'
  import FilePreviewModal from '../components/FilePreviewModal.svelte'

  export let sessions: main.SessionView[] = []
  export let pending: main.UploadView[] = []
  export let pendingBatches: main.BatchView[] = []
  export let batches: main.BatchView[] = []
  export let uploads: main.UploadView[] = []
  export let downloads: main.DownloadView[] = []
  export let files: main.SharedFileView[] = []
  export let sources: main.SharedSourceView[] = []
  export let storageStatus: transfer.StorageStatus | null = null
  export let interfaces: netenv.View[] = []
  export let networkState: netenv.NetworkState | null = null
  export let refreshingNetwork: boolean = false
  export let onRefreshNetwork: () => void = () => {}
  export let selectedIp: string = ''
  export let serverAddress: string = ''
  export let localHttpsStatus: main.LocalHTTPSStatus | null = null
  export let qrUseHttps: boolean = false
  export let sessionPinCode: string = ''
  export let sessionMaxDownloads: number = 0
  export let sessionDurationMinutes: number = 0
  export let toggleQrHttpsAction: (useHttps: boolean) => void = () => {}
  export let qrUrl: string = ''
  export let qrError: string = ''
  export let qrKey: string = ''
  export let starting: boolean = false
  export let picking: boolean = false
  export let pickingFolder: boolean = false
  export let textMessages: main.TextMessageView[] = []
  export let textInput: string = ''
  export let sendingText: boolean = false
  export let isBusy: (key: string) => boolean = () => false

  export let startSession: () => void = () => {}
  export let endSession: (key: string) => void = () => {}
  export let fetchQR: (key: string) => void = () => {}
  export let pickFiles: () => void = () => {}
  export let pickFolder: () => void = () => {}
  export let revoke: (id: string) => void = () => {}
  export let revokeSource: (id: string) => void = () => {}
  export let clearAllShared: () => void = () => {}
  export let decide: (u: main.UploadView, approve: boolean) => void = () => {}
  export let decideBatch: (b: main.BatchView, approve: boolean) => void = () => {}
  export let decideBatchWithPolicy: (b: main.BatchView, policy: string) => void = () => {}
  export let cancelUpload: (id: string) => void = () => {}
  export let cancelBatch: (b: main.BatchView) => void = () => {}
  export let pauseBatch: (b: main.BatchView) => void = () => {}
  export let resumeBatch: (b: main.BatchView) => void = () => {}
  export let discardBatch: (b: main.BatchView) => void = () => {}
  export let discardUpload: (id: string) => void = () => {}
  export let queuePaused: boolean = false
  export let toggleQueuePaused: () => void = () => {}
  export let pauseBatchItem: (batchId: string, itemId: string) => void = () => {}
  export let resumeBatchItem: (batchId: string, itemId: string) => void = () => {}
  export let prioritizeBatchItem: (batchId: string, itemId: string) => void = () => {}
  export let prioritizeBatch: (b: main.BatchView) => void = () => {}
  export let reorderBatchItems: (batchId: string, itemIds: string[]) => void = () => {}

  let expandedBatchQueueIds: Record<string, boolean> = {}
  let dragItemState: { batchId: string; itemId: string } | null = null

  function toggleBatchQueueDetails(batchId: string) {
    expandedBatchQueueIds = { ...expandedBatchQueueIds, [batchId]: !expandedBatchQueueIds[batchId] }
  }

  function onQueueItemDragStart(batchId: string, itemId: string) {
    dragItemState = { batchId, itemId }
  }

  function onQueueItemDrop(batch: main.BatchView, targetItemId: string) {
    if (!dragItemState || dragItemState.batchId !== batch.id || dragItemState.itemId === targetItemId) {
      dragItemState = null
      return
    }
    const ids = batch.items.map((it) => it.id)
    const fromIdx = ids.indexOf(dragItemState.itemId)
    const toIdx = ids.indexOf(targetItemId)
    dragItemState = null
    if (fromIdx < 0 || toIdx < 0 || fromIdx === toIdx) return
    const nextIds = [...ids]
    const [moved] = nextIds.splice(fromIdx, 1)
    nextIds.splice(toIdx, 0, moved)
    reorderBatchItems(batch.id, nextIds)
  }
  export let sendTextAction: () => void = () => {}
  export let clearTextAction: () => void = () => {}
  export let copyTextToClipboard: (text: string) => void = () => {}
  export let showToast: (msg: string, type?: any) => void = () => {}
  export let handleOpenDownloadFolder: () => void = () => {}
  export let visibilityState: devices.VisibilityState | null = null
  export let shortCode: session.ShortCodeView | null = null
  export let clipboardStatus: clipboard.StatusView | null = null
  export let toggleClipboardSyncAction: () => void = () => {}
  export let toggleClipboardPauseAction: () => void = () => {}
  export let setVisibilityModeAction: (mode: string) => void = () => {}
  export let setQRSharingPausedAction: (paused: boolean) => void = () => {}
  export let revokeAllSessionsAction: () => void = () => {}
  export let regenerateShortCodeAction: (key: string) => void = () => {}
  export let goToHistory: () => void = () => {}
  export let onMediaShared: () => void = () => {}

  let mediaOptOpen: boolean = false
  let mediaOptPaths: string[] = []
  let mediaOptPreset: string = 'original'
  let mediaCaps: media.Capabilities | null = null
  let mediaEstimate: media.EstimateSummary | null = null
  let mediaPreparing: boolean = false
  let mediaError: string = ''

  async function openMediaOptimizer() {
    mediaError = ''
    try {
      const paths = await PickMediaFilesForOptimization()
      if (!paths || paths.length === 0) return
      mediaOptPaths = paths
      mediaPresetToOriginal()
      mediaCaps = await GetMediaCapabilities()
      mediaEstimate = await EstimateMediaOptimization(paths, mediaOptPreset)
      mediaOptOpen = true
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
    }
  }

  function mediaPresetToOriginal() {
    mediaOptPreset = 'original'
  }

  async function updateMediaPreset(preset: string) {
    mediaOptPreset = preset
    mediaError = ''
    if (mediaOptPaths.length === 0) return
    try {
      mediaEstimate = await EstimateMediaOptimization(mediaOptPaths, mediaOptPreset)
    } catch (err: any) {
      mediaError = err?.message || String(err)
    }
  }

  async function confirmMediaShare() {
    if (mediaOptPaths.length === 0) return
    mediaPreparing = true
    mediaError = ''
    try {
      await ShareFilesWithOptimization(mediaOptPaths, mediaOptPreset)
      mediaOptOpen = false
      mediaOptPaths = []
      mediaEstimate = null
      mediaOptPreset = 'original'
      onMediaShared()
      showToast('Media added to shared files', 'success')
    } catch (err: any) {
      mediaError = err?.message || String(err)
    } finally {
      mediaPreparing = false
    }
  }

  function copyShortCode() {
    if (!shortCode?.code) return
    copyTextToClipboard(shortCode.code)
    showToast('Copied 6-digit connection code', 'success')
  }

  function formatVisibilityCountdown(sec: number): string {
    if (!sec || sec <= 0) return '0:00'
    const m = Math.floor(sec / 60)
    const s = sec % 60
    return `${m}:${s.toString().padStart(2, '0')}`
  }

  let networkDetailsOpen: boolean = false
  let sharedViewMode: 'list' | 'grid' = 'list'
  let failedSharedThumbs: Record<string, boolean> = {}
  let pendingThumbUrls: Record<string, string> = {}

  let previewOpen = false
  let previewLoading = false
  let previewData: main.FilePreviewView | null = null
  let previewError = ''
  let previewIndex = -1

  $: previewableFiles = files.filter((f) => f.previewSupported)

  async function openSharedPreview(fileId: string): Promise<void> {
    previewIndex = previewableFiles.findIndex((f) => f.id === fileId)
    previewOpen = true
    previewLoading = true
    previewError = ''
    previewData = null
    try {
      previewData = await GetSharedFilePreview(fileId)
    } catch (err: any) {
      previewError = err?.message || String(err)
    } finally {
      previewLoading = false
    }
  }

  function stepSharedPreview(delta: number): void {
    const nextIdx = previewIndex + delta
    if (nextIdx >= 0 && nextIdx < previewableFiles.length) {
      void openSharedPreview(previewableFiles[nextIdx].id)
    }
  }

  async function refreshPendingThumbs(): Promise<void> {
    const nextMap: Record<string, string> = {}
    for (const u of pending) {
      if (!u.thumbSupported) continue
      const key = `u:${u.id}`
      if (pendingThumbUrls[key]) {
        nextMap[key] = pendingThumbUrls[key]
        continue
      }
      try {
        const url = await GetUploadThumbnail(u.id)
        if (url) nextMap[key] = url
      } catch {
        // fallback to badge
      }
    }
    for (const b of pendingBatches) {
      for (const item of b.items.slice(0, 4)) {
        if (!item.thumbSupported) continue
        const key = `b:${b.id}:${item.id}`
        if (pendingThumbUrls[key]) {
          nextMap[key] = pendingThumbUrls[key]
          continue
        }
        try {
          const url = await GetPendingItemThumbnail(b.id, item.id)
          if (url) nextMap[key] = url
        } catch {
          // fallback to badge
        }
      }
    }
    pendingThumbUrls = nextMap
  }

  $: if (pending.length > 0 || pendingBatches.length > 0) {
    void refreshPendingThumbs()
  }

  $: currentNetwork = interfaces.length === 1
    ? interfaces[0]
    : interfaces.find((item) => item.ip === selectedIp) ?? (interfaces[0] || null)

  $: totalSharedFiles = files.length + sources.reduce((acc, s) => acc + (s.itemCount || 1), 0)
  $: totalSharedBytes = files.reduce((acc, f) => acc + (f.size || 0), 0) + sources.reduce((acc, s) => acc + (s.totalBytes || 0), 0)

  function activeUpload(u: main.UploadView): boolean {
    return ['pending', 'approved', 'uploading', 'interrupted', 'paused'].includes(u.state)
  }
  function activeDownload(d: main.DownloadView): boolean {
    return ['starting', 'transferring', 'finalizing', 'paused'].includes(d.state)
  }
  function downloadStateLabel(d: main.DownloadView): string {
    if (d.state === 'paused') return `Paused, ${formatBytes(d.written)} of ${formatBytes(d.size)}`
    if (d.state === 'starting') return 'Starting…'
    if (d.state === 'finalizing') return 'Finishing…'
    return d.state
  }
  function activeBatch(b: main.BatchView): boolean {
    return b.approvalState === 'approved' && ['queued', 'transferring', 'interrupted', 'paused'].includes(b.state)
  }
  function finishedBatch(b: main.BatchView): boolean {
    return ['completed', 'failed', 'canceled', 'rejected', 'discarded'].includes(b.state)
  }
  function batchName(b: main.BatchView): string {
    return b.rootName || `${b.totalItemCount} ${b.totalItemCount === 1 ? 'file' : 'files'}`
  }
  function currentItem(b: main.BatchView): main.BatchItemView | undefined {
    return b.items.find((item) => item.state === 'transferring' || item.state === 'interrupted' || item.state === 'paused')
  }
  function doneItems(b: main.BatchView): number {
    return b.items.filter((item) => item.state === 'completed').length
  }
  function batchStateLabel(b: main.BatchView): string {
    const item = currentItem(b)
    if (b.state === 'paused') return 'Paused, partial bytes saved'
    if (b.state === 'interrupted') return item ? `Interrupted on ${item.displayName}, ready to resume` : 'Interrupted, ready to resume'
    if (b.state === 'completed' && b.skippedCount && b.skippedCount > 0) {
      return `Completed (${b.skippedCount} duplicate${b.skippedCount === 1 ? '' : 's'} skipped)`
    }
    if (item && item.resumable && item.state === 'transferring') return `Resuming ${item.displayName}`
    if (item && item.state === 'transferring') return `Uploading ${item.displayName}`
    return 'Queued'
  }
  function uploadStateLabel(u: main.UploadView): string {
    switch (u.state) {
      case 'uploading': return u.resumable ? 'Resuming' : 'Uploading'
      case 'paused': return 'Paused'
      case 'interrupted': return 'Interrupted, ready to resume'
      case 'approved': return 'Approved'
      case 'pending': return 'Pending'
      case 'completed': return 'Completed'
      case 'failed': return 'Failed'
      case 'discarded': return 'Discarded'
      case 'canceled': return 'Canceled'
      default: return u.state
    }
  }

  function getExt(name: string): string {
    const parts = name.split('.')
    return parts.length > 1 ? parts.pop()?.toUpperCase() || 'FILE' : 'FILE'
  }

  function copySessionUrl() {
    if (!serverAddress) return
    const url = (qrUseHttps && localHttpsStatus?.active && localHttpsStatus?.httpsUrl)
      ? localHttpsStatus.httpsUrl
      : (serverAddress.startsWith('http') ? serverAddress : `http://${serverAddress}`)
    copyTextToClipboard(url)
    showToast('Copied connection address to clipboard', 'success')
  }
</script>

<div class="personal-view-container">
  <!-- 1. HERO CONNECTION HUB -->
  <section class="connection-hub-card" class:active-session={sessions.length > 0}>
    {#if sessions.length === 0}
      <!-- INACTIVE: READY TO CONNECT -->
      <div class="hub-inactive-grid">
        <div class="hub-info-col">
          <div class="hub-pill-row">
            {#if visibilityState?.qrSharingPaused}
              <span class="hub-status-chip warning">
                <span class="chip-pulse warn"></span>
                QR Sharing Paused
              </span>
            {:else if refreshingNetwork}
              <span class="hub-status-chip scanning">
                <span class="chip-spinner"></span>
                Detecting network…
              </span>
            {:else if networkState?.status === 'no_network' || interfaces.length === 0}
              <span class="hub-status-chip disconnected">
                <span class="chip-pulse off"></span>
                No Network Connection
              </span>
            {:else if networkState?.status === 'selected_unavailable'}
              <span class="hub-status-chip warning">
                <span class="chip-pulse warn"></span>
                Preferred Interface Unavailable
              </span>
            {:else}
              <span class="hub-status-chip ready">
                <span class="chip-pulse"></span>
                Ready to Pair
              </span>
            {/if}

            {#if currentNetwork && interfaces.length > 0 && networkState?.status !== 'no_network'}
              <span class="hub-network-chip">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                  <path d="M5 12.55a11 11 0 0 1 14.08 0"/>
                  <path d="M1.42 9a16 16 0 0 1 21.16 0"/>
                  <path d="M8.53 16.11a6 6 0 0 1 6.95 0"/>
                  <line x1="12" y1="20" x2="12.01" y2="20"/>
                </svg>
                {currentNetwork.friendlyName || currentNetwork.name || 'Wi-Fi'} ({currentNetwork.ip})
              </span>
            {/if}

            <button
              type="button"
              class="hub-refresh-btn"
              class:spinning={refreshingNetwork}
              on:click={onRefreshNetwork}
              disabled={refreshingNetwork}
              title="Refresh network status"
              aria-label="Refresh network status"
            >
              <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path d="M21.5 2v6h-6M21.34 15.57a10 10 0 1 1-.57-8.38l5.67-5.67"/>
              </svg>
            </button>
          </div>

          {#if networkState?.status === 'selected_unavailable' && networkState?.error}
            <div class="hub-fallback-hint">
              {networkState.error}
            </div>
          {/if}

          <h2 class="hub-heading">Fast, Private Local File Transfer</h2>
          {#if networkState?.status === 'no_network' || interfaces.length === 0}
            <p class="hub-desc" style="color: var(--danger-text);">
              Flitnix requires a usable local network interface (such as Wi-Fi or Ethernet) to transfer files directly to your phone. Connect this computer to a local network and refresh.
            </p>
          {:else}
            <p class="hub-desc">
              Pair your desktop directly with any phone browser. Transfers stream at full local Wi-Fi speeds without cloud servers, accounts, or mobile app installation.
            </p>
          {/if}

          <div class="hub-network-selector-row">
            {#if interfaces.length > 1}
              <div class="network-select-wrap">
                <label for="hub-iface-select">Select Network Adapter:</label>
                <select id="hub-iface-select" class="text-input compact" bind:value={selectedIp}>
                  {#each interfaces as iface (iface.ip)}
                    <option value={iface.ip}>
                      {iface.friendlyName || iface.name} ({iface.ip})
                    </option>
                  {/each}
                </select>
              </div>
            {/if}

            <button
              type="button"
              class="details-toggle-btn"
              on:click={() => { networkDetailsOpen = !networkDetailsOpen }}
            >
              {networkDetailsOpen ? 'Hide Network Details ▲' : 'Advanced Network Details ▼'}
            </button>
          </div>

          {#if networkDetailsOpen && currentNetwork}
            <div class="network-details-drawer">
              <dl class="details-grid">
                <div><dt>Adapter</dt><dd>{currentNetwork.name || 'Default'}</dd></div>
                <div><dt>Family</dt><dd>{currentNetwork.family || 'IPv4'}</dd></div>
                <div><dt>Address</dt><dd>{currentNetwork.ip}</dd></div>
                <div><dt>Prefix / CIDR</dt><dd>{currentNetwork.cidr || 'N/A'}</dd></div>
                <div><dt>Type</dt><dd>{currentNetwork.type || 'Local LAN'}</dd></div>
                <div><dt>QR Suitable</dt><dd>{currentNetwork.suitableForQR !== false ? 'Yes (Local LAN)' : 'No'}</dd></div>
              </dl>
            </div>
          {/if}

          <div class="network-details-drawer" style="margin-top: var(--space-xs);">
            <div style="display:flex; flex-wrap:wrap; gap: var(--space-sm); align-items:flex-end;">
              <div style="min-width:140px; flex:1;">
                <label for="session-pin-input" style="font-size:11.5px; font-weight: 500; display:block; margin-bottom: var(--space-2xs);">Access PIN (Optional)</label>
                <input
                  id="session-pin-input"
                  type="password"
                  class="text-input compact"
                  maxlength="32"
                  bind:value={sessionPinCode}
                  placeholder="4-32 chars (blank = none)"
                />
              </div>
              <div style="min-width:130px;">
                <label for="session-dl-limit" style="font-size:11.5px; font-weight: 500; display:block; margin-bottom: var(--space-2xs);">Download Limit</label>
                <select id="session-dl-limit" class="text-input compact" bind:value={sessionMaxDownloads}>
                  <option value={0}>Unlimited</option>
                  <option value={1}>1-Time Self-Destruct</option>
                  <option value={3}>3 Downloads</option>
                  <option value={5}>5 Downloads</option>
                  <option value={10}>10 Downloads</option>
                </select>
              </div>
              <div style="min-width:130px;">
                <label for="session-expiry-select" style="font-size:11.5px; font-weight: 500; display:block; margin-bottom: var(--space-2xs);">Session Expiry</label>
                <select id="session-expiry-select" class="text-input compact" bind:value={sessionDurationMinutes}>
                  <option value={0}>Default (10m idle)</option>
                  <option value={5}>5 Minutes</option>
                  <option value={15}>15 Minutes</option>
                  <option value={60}>1 Hour</option>
                  <option value={1440}>24 Hours</option>
                </select>
              </div>
            </div>
          </div>
        </div>

        <div class="hub-action-col">
          <div class="hub-action-box">
            <div class="action-icon-circle">
              <svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <rect x="2" y="2" width="20" height="8" rx="2" ry="2"/>
                <rect x="2" y="14" width="20" height="8" rx="2" ry="2"/>
                <line x1="6" y1="6" x2="6.01" y2="6"/>
                <line x1="6" y1="18" x2="6.01" y2="18"/>
              </svg>
            </div>
            <button
              type="button"
              class="button primary large full-width"
              on:click={startSession}
              disabled={starting || interfaces.length === 0 || networkState?.status === 'no_network'}
            >
              {#if starting}
                Starting Session…
              {:else if networkState?.status === 'no_network' || interfaces.length === 0}
                No Network Available
              {:else}
                Start Transfer Session
              {/if}
            </button>
            <span class="hub-action-tip">
              {#if networkState?.status === 'no_network' || interfaces.length === 0}
                Connect to Wi-Fi or Ethernet to enable transfers
              {:else}
                Prepares local connection on port 43821
              {/if}
            </span>
          </div>
        </div>
      </div>
    {:else}
      <!-- ACTIVE: SESSION LIVE WITH QR CODE -->
      <div class="hub-active-grid">
        <div class="hub-qr-col">
          <div class="qr-frame-box">
            {#if qrUrl}
              <img src={qrUrl} alt="Pairing QR Code" class="active-qr-img" />
            {:else if qrError}
              <div class="qr-loading" style="color: var(--danger-text); font-size: 11px;">{qrError}</div>
            {:else}
              <div class="qr-loading">Generating QR code…</div>
            {/if}
            <div class="qr-corner top-left"></div>
            <div class="qr-corner top-right"></div>
            <div class="qr-corner bottom-left"></div>
            <div class="qr-corner bottom-right"></div>
          </div>
          <span class="qr-caption">Scan with phone camera</span>
          {#if shortCode}
            <div class="short-code-block" aria-label="6-digit one-time connection code">
              <div class="short-code-head">
                <span>One-time code</span>
                {#if shortCode.active}
                  <span class="short-code-ttl tabular">{formatVisibilityCountdown(shortCode.remainingSeconds)}</span>
                {:else if shortCode.used}
                  <span class="short-code-state">Used</span>
                {:else if shortCode.expired}
                  <span class="short-code-state">Expired</span>
                {/if}
              </div>
              {#if shortCode.active && shortCode.formattedCode}
                <div class="short-code-value tabular">{shortCode.formattedCode}</div>
                <div class="short-code-actions">
                  <button type="button" class="button ghost small" on:click={copyShortCode}>Copy</button>
                  <button type="button" class="button ghost small" on:click={() => regenerateShortCodeAction(qrKey)}>New Code</button>
                </div>
              {:else}
                <button type="button" class="button secondary small" on:click={() => regenerateShortCodeAction(qrKey)}>
                  Generate 6-Digit Code
                </button>
              {/if}
            </div>
          {/if}
        </div>

        <div class="hub-active-details-col">
          <div class="active-status-bar">
            {#if visibilityState?.qrSharingPaused}
              <span class="hub-status-chip warning">
                <span class="chip-pulse warn"></span>
                QR Sharing Paused
              </span>
            {:else if refreshingNetwork}
              <span class="hub-status-chip scanning">
                <span class="chip-spinner"></span>
                Detecting network…
              </span>
            {:else if networkState?.status === 'no_network' || interfaces.length === 0}
              <span class="hub-status-chip disconnected">
                <span class="chip-pulse off"></span>
                Network Disconnected
              </span>
            {:else}
              <span class="hub-status-chip online">
                <span class="chip-pulse active"></span>
                Session Live &amp; Listening
              </span>
            {/if}
            {#if qrUseHttps && localHttpsStatus?.active}
              <span class="hub-status-chip ready" title="TLS 1.3 encrypted local HTTPS origin (Local Root CA)">
                 Local HTTPS (TLS 1.3)
              </span>
            {:else}
              <span class="hub-network-chip" title="Unencrypted local network HTTP for zero-install QR scanning">
                Local HTTP
              </span>
            {/if}
            <span class="muted" style="font-size: 12px;">Port 43821, Ephemeral Token</span>
            {#if sessions[0]?.pinRequired}
              <span class="hub-status-chip ready" title="Phone/browser must verify the session PIN before accessing files"> PIN Protected</span>
            {/if}
            {#if (sessions[0]?.maxDownloads ?? 0) > 0}
              <span class="hub-network-chip" title="Completed and remaining download allowance for this session">
                {sessions[0].maxDownloads === 1 ? '1-Time Self-Destruct' : `${sessions[0].remainingDownloads}/${sessions[0].maxDownloads} DL left`}
              </span>
            {/if}
            {#if sessions[0]?.hardExpiresAt && !String(sessions[0].hardExpiresAt).startsWith('0001-')}
              <span class="hub-network-chip tabular">Expires {fmtTime(sessions[0].hardExpiresAt)}</span>
            {/if}
            <button
              type="button"
              class="hub-refresh-btn"
              class:spinning={refreshingNetwork}
              on:click={onRefreshNetwork}
              disabled={refreshingNetwork}
              title="Refresh network status"
              aria-label="Refresh network status"
            >
              <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path d="M21.5 2v6h-6M21.34 15.57a10 10 0 1 1-.57-8.38l5.67-5.67"/>
              </svg>
            </button>
          </div>

          <h3 class="active-heading">Connect your phone to begin</h3>
          {#if networkState?.status === 'no_network' || interfaces.length === 0}
            <p class="active-instructions" style="color: var(--danger-text);">
              Network connection was lost. Reconnect this computer to Wi-Fi or phone hotspot to continue transfers.
            </p>
          {:else}
            <p class="active-instructions">
              1. Scan the QR code with your phone camera, or open your mobile browser to the address below.<br>
              2. Both devices must be on the same local network (<strong>{currentNetwork?.friendlyName || 'Wi-Fi'}</strong>).
            </p>
          {/if}

          <div class="active-url-box">
            {#if networkState?.status === 'no_network' || !serverAddress}
              <span class="url-text" style="color: var(--danger-text); font-style: italic;">Waiting for network reconnection…</span>
            {:else}
              <span class="url-text">{qrUseHttps && localHttpsStatus?.active && localHttpsStatus?.httpsUrl ? localHttpsStatus.httpsUrl : `http://${serverAddress}`}</span>
              <button type="button" class="button ghost small copy-btn" on:click={copySessionUrl}>
                Copy Address
              </button>
            {/if}
          </div>

          {#if localHttpsStatus?.active}
            <div class="active-controls-row" style="margin-bottom: var(--space-2xs);">
              <button
                type="button"
                class="button {qrUseHttps ? 'primary' : 'ghost'} small"
                on:click={() => toggleQrHttpsAction(!qrUseHttps)}
              >
                {qrUseHttps ? 'Using Local HTTPS QR (Switch to Local HTTP)' : 'Use Local HTTPS QR (PWA / TLS 1.3)'}
              </button>
              {#if localHttpsStatus.caDownloadUrl}
                <button
                  type="button"
                  class="button ghost small"
                  on:click={() => { copyTextToClipboard(localHttpsStatus?.caDownloadUrl || ''); showToast('Copied Local CA download link', 'info') }}
                >
                  Copy CA Link
                </button>
              {/if}
            </div>
          {/if}

          <div class="active-controls-row">
            <button type="button" class="button ghost small" on:click={() => fetchQR(qrKey)}>
              ↻ Regenerate QR
            </button>
            <button
              type="button"
              class="button secondary small"
              on:click={() => setQRSharingPausedAction(!(visibilityState?.qrSharingPaused ?? false))}
            >
              {visibilityState?.qrSharingPaused ? '▶ Resume QR Sharing' : '⏸ Pause QR Sharing'}
            </button>
            <button
              type="button"
              class="button danger small"
              on:click={() => endSession(qrKey)}
              disabled={isBusy(`end:${qrKey}`)}
            >
              End Session
            </button>
            {#if sessions.length > 1}
              <button
                type="button"
                class="button danger small"
                on:click={revokeAllSessionsAction}
              >
                Revoke All ({sessions.length})
              </button>
            {/if}
          </div>

          <!-- G15 Visibility Mode Switcher -->
          <div class="visibility-switcher-box" aria-label="Device Visibility Mode">
            <div class="visibility-switcher-head">
              <span class="visibility-lbl">Discovery &amp; Access Visibility</span>
              {#if visibilityState?.mode === 'temporary_everyone' && (visibilityState?.remainingSeconds ?? 0) > 0}
                <span class="visibility-countdown tabular">
                  Reverts in {formatVisibilityCountdown(visibilityState.remainingSeconds)}
                </span>
              {/if}
            </div>
            <div class="visibility-pills-row">
              <button
                type="button"
                class="vis-pill"
                class:active={visibilityState?.mode === 'hidden'}
                on:click={() => setVisibilityModeAction('hidden')}
              >Hidden</button>
              <button
                type="button"
                class="vis-pill"
                class:active={!visibilityState?.mode || visibilityState?.mode === 'trusted'}
                on:click={() => setVisibilityModeAction('trusted')}
              >Trusted Only</button>
              <button
                type="button"
                class="vis-pill"
                class:active={visibilityState?.mode === 'temporary_everyone'}
                on:click={() => setVisibilityModeAction('temporary_everyone')}
              >Everyone (10m)</button>
              <button
                type="button"
                class="vis-pill"
                class:active={visibilityState?.mode === 'everyone'}
                on:click={() => setVisibilityModeAction('everyone')}
              >Everyone</button>
            </div>
            <span class="visibility-help">
              {#if visibilityState?.mode === 'hidden'}
                Suppresses LAN discovery &amp; unsolicited requests. Explicitly created QR sessions stay active unless paused.
              {:else if visibilityState?.mode === 'temporary_everyone'}
                Open LAN discovery for 10 minutes, then reverts automatically to {visibilityState.previousRestrictiveMode === 'hidden' ? 'Hidden' : 'Trusted Only'}.
              {:else if visibilityState?.mode === 'everyone'}
                Discoverable on local network; unknown devices still require manual approval.
              {:else}
                Accepts paired trusted devices without exposing your computer publicly.
              {/if}
            </span>
          </div>
        </div>
      </div>
    {/if}
  </section>

  <!-- 2. ACTIVE TRANSFERS DOCK (Dynamic when transfers are running) -->
  {#if uploads.some(activeUpload) || downloads.some(activeDownload) || batches.some(activeBatch)}
    <section class="active-transfers-dock" aria-live="polite">
      <div class="dock-header">
        <div class="dock-title-group">
          <span class="dock-pulse"></span>
          <h4>Active Transfers</h4>
          {#if queuePaused}
            <span class="badge warn">Queue Paused</span>
          {/if}
        </div>
        <div class="header-right-actions">
          <button type="button" class="button ghost small" on:click={toggleQueuePaused} disabled={isBusy('queue-toggle')}>
            {queuePaused ? 'Resume Queue' : 'Pause Queue'}
          </button>
          <span class="dock-badge">
            {uploads.filter(activeUpload).length + downloads.filter(activeDownload).length + batches.filter(activeBatch).length} in progress
          </span>
        </div>
      </div>

      <div class="dock-cards-list">
        <!-- Outgoing Downloads -->
        {#each downloads.filter(activeDownload) as d (d.id)}
          <div class="transfer-card outgoing">
            <div class="transfer-card-header">
              <div class="transfer-direction-badge outgoing">
                <span>Sending to Phone</span>
              </div>
              <span class="transfer-meta-rate tabular">{speed(d.speed)}</span>
            </div>

            <div class="transfer-filename-row">
              <strong class="transfer-name">{d.name}</strong>
              <span class="transfer-percent tabular">{percent(d.written, d.size)}%</span>
            </div>

            <ProgressBar value={percent(d.written, d.size)} variant="primary" size="sm" />

            <div class="transfer-card-footer">
              <span class="transfer-bytes tabular">
                {formatBytes(d.written)} of {formatBytes(d.size)}
                {#if calcEta(d.written, d.size, d.speed)}
                 , ETA {calcEta(d.written, d.size, d.speed)}
                {/if}
              </span>
              <span class="transfer-substatus">{downloadStateLabel(d)}</span>
            </div>
          </div>
        {/each}

        <!-- Incoming Batches -->
        {#each batches.filter(activeBatch) as b (b.id)}
          <div class="transfer-card incoming">
            <div class="transfer-card-header">
              <div class="transfer-direction-badge incoming">
                <span>P Receiving Batch from Phone</span>
              </div>
              <div class="header-right-actions">
                {#if b.items.length > 1}
                  <button type="button" class="button ghost small" on:click={() => toggleBatchQueueDetails(b.id)}>
                    {expandedBatchQueueIds[b.id] ? 'Hide Queue' : `Queue (${b.items.length})`}
                  </button>
                {/if}
                {#if batches.filter(activeBatch).length > 1}
                  <button type="button" class="button ghost small" on:click={() => prioritizeBatch(b)} disabled={isBusy(`prio-batch:${b.id}`)}>Prioritize Batch</button>
                {/if}
                {#if b.state === 'paused'}
                  <button type="button" class="button primary small" on:click={() => resumeBatch(b)} disabled={isBusy(`resume-batch:${b.id}`)}>Resume</button>
                  <button type="button" class="cancel-text-btn" on:click={() => discardBatch(b)} disabled={isBusy(`discard-batch:${b.id}`)}>Discard Partial Upload</button>
                {:else if b.state === 'interrupted'}
                  <button type="button" class="button primary small" on:click={() => resumeBatch(b)} disabled={isBusy(`resume-batch:${b.id}`)}>Resume</button>
                  <button type="button" class="cancel-text-btn" on:click={() => discardBatch(b)} disabled={isBusy(`discard-batch:${b.id}`)}>Discard Partial Upload</button>
                {:else}
                  <button type="button" class="button ghost small" on:click={() => pauseBatch(b)} disabled={isBusy(`pause-batch:${b.id}`)}>Pause</button>
                  <button type="button" class="cancel-text-btn" on:click={() => cancelBatch(b)}>Cancel</button>
                {/if}
              </div>
            </div>

            <div class="transfer-filename-row">
              <strong class="transfer-name">Batch: {batchName(b)} ({doneItems(b)} of {b.totalItemCount} files)</strong>
              <span class="transfer-percent tabular">{percent(b.transferredBytes, b.declaredTotalBytes)}%</span>
            </div>

            <ProgressBar value={percent(b.transferredBytes, b.declaredTotalBytes)} variant="primary" size="sm" />

            <div class="transfer-card-footer">
              <span class="transfer-bytes tabular">
                {formatBytes(b.transferredBytes)} of {formatBytes(b.declaredTotalBytes)}
              </span>
              <span class="transfer-substatus">
                {batchStateLabel(b)}
              </span>
            </div>

            {#if expandedBatchQueueIds[b.id] && b.items.length > 0}
              <div class="batch-queue-items" role="list" aria-label="Batch queue items">
                {#each b.items as it (it.id)}
                  <div
                    class="batch-queue-row"
                    role="listitem"
                    draggable={it.state === 'queued' || it.state === 'interrupted' || it.state === 'paused'}
                    on:dragstart={() => onQueueItemDragStart(b.id, it.id)}
                    on:dragover={(e) => e.preventDefault()}
                    on:drop={() => onQueueItemDrop(b, it.id)}
                  >
                    <span class="queue-drag-handle" title="Drag to reorder">⋮⋮</span>
                    <span class="queue-item-name" title={it.displayName}>{it.displayName}</span>
                    <span class="queue-item-meta tabular">{formatBytes(it.transferred)}/{formatBytes(it.declaredSize)}, {it.state}</span>
                    <div class="queue-item-actions">
                      {#if it.state === 'queued' || it.state === 'interrupted'}
                        <button type="button" class="button ghost small" on:click={() => prioritizeBatchItem(b.id, it.id)} disabled={isBusy(`prio-item:${b.id}:${it.id}`)}>Next</button>
                        <button type="button" class="button ghost small" on:click={() => pauseBatchItem(b.id, it.id)} disabled={isBusy(`pause-item:${b.id}:${it.id}`)}>Pause</button>
                      {:else if it.state === 'paused'}
                        <button type="button" class="button primary small" on:click={() => resumeBatchItem(b.id, it.id)} disabled={isBusy(`resume-item:${b.id}:${it.id}`)}>Resume</button>
                      {:else if it.state === 'transferring'}
                        <button type="button" class="button ghost small" on:click={() => pauseBatchItem(b.id, it.id)} disabled={isBusy(`pause-item:${b.id}:${it.id}`)}>Pause</button>
                      {/if}
                    </div>
                  </div>
                {/each}
              </div>
            {/if}
          </div>
        {/each}

        <!-- Incoming Single Uploads -->
        {#each uploads.filter(activeUpload) as u (u.id)}
          <div class="transfer-card incoming">
            <div class="transfer-card-header">
              <div class="transfer-direction-badge incoming">
                <span>P Receiving from Phone</span>
              </div>
              <div class="header-right-actions">
                <span class="transfer-meta-rate tabular">{speed(u.speed)}</span>
                {#if u.state === 'interrupted' || u.state === 'paused'}
                  <button type="button" class="cancel-text-btn" on:click={() => discardUpload(u.id)} disabled={isBusy(`discard-upload:${u.id}`)}>Discard Partial Upload</button>
                {:else}
                  <button type="button" class="cancel-text-btn" on:click={() => cancelUpload(u.id)}>Cancel</button>
                {/if}
              </div>
            </div>

            <div class="transfer-filename-row">
              <strong class="transfer-name">{u.name}</strong>
              <span class="transfer-percent tabular">{(u.state === 'uploading' || u.state === 'interrupted' || u.state === 'paused') ? `${percent(u.uploaded, u.size)}%` : uploadStateLabel(u)}</span>
            </div>

            <ProgressBar value={percent(u.uploaded, u.size)} variant="primary" size="sm" />

            <div class="transfer-card-footer">
              <span class="transfer-bytes tabular">
                {formatBytes(u.uploaded)} of {formatBytes(u.size)}
                {#if calcEta(u.uploaded, u.size, u.speed)}
                 , ETA {calcEta(u.uploaded, u.size, u.speed)}
                {/if}
              </span>
              <span class="transfer-substatus">{uploadStateLabel(u)}</span>
            </div>
          </div>
        {/each}
      </div>
    </section>
  {/if}

  <!-- 3. MAIN TWO-COLUMN WORKSPACE: SEND vs RECEIVE -->
  <div class="transfer-workspace-grid">
    <!-- LEFT: SEND TO PHONE (Shared Files & Folders) -->
    <div class="workspace-column send-column">
      <div class="column-card drop-target-box">
        <div class="card-head-row">
          <div>
            <h3>Send to phone</h3>
          </div>
          <span class="count-pill">{totalSharedFiles}</span>
        </div>
        <p class="column-desc">Files added here can be downloaded directly on your paired phone.</p>

        <!-- Drop & Pick Area -->
        <div class="drop-zone-interactive">
          <div class="drop-zone-icon">
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
              <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
              <polyline points="17 8 12 3 7 8"/>
              <line x1="12" y1="3" x2="12" y2="15"/>
            </svg>
          </div>
          <div class="drop-zone-text">
            <strong>Drag and drop files or folders here</strong>
            <span>or choose items from your computer</span>
          </div>
          <div class="drop-zone-btn-row">
            <button
              type="button"
              class="button secondary small"
              on:click={pickFiles}
              disabled={picking || pickingFolder}
            >
              {picking ? 'Opening…' : '+ Choose Files'}
            </button>
            <button
              type="button"
              class="button ghost small"
              on:click={pickFolder}
              disabled={picking || pickingFolder}
            >
              {pickingFolder ? 'Reading…' : '+ Choose Folder'}
            </button>
            <button
              type="button"
              class="button ghost small"
              on:click={openMediaOptimizer}
              disabled={picking || pickingFolder || mediaPreparing}
            >
              O Optimize Media…
            </button>
          </div>
        </div>

        {#if mediaOptOpen}
          <div class="media-options" style="margin-top: var(--space-sm); padding: var(--space-sm); border: 1px solid var(--border-base); border-radius: 0; background: var(--bg-surface-elevated);">
            <div style="display:flex; justify-content:space-between; align-items:center; gap: var(--space-xs); margin-bottom: var(--space-xs);">
              <strong>Consent-Based Media Optimization ({mediaOptPaths.length} file(s))</strong>
              <button type="button" class="button ghost small" on:click={() => { mediaOptOpen = false; mediaOptPaths = [] }}>Cancel</button>
            </div>
            <div style="display:flex; flex-wrap:wrap; gap: var(--space-xs); align-items:center; margin-bottom: var(--space-xs);">
              <label for="desktop-media-preset" style="font-size:12.5px; color:var(--text-secondary);">Quality / Format:</label>
              <select
                id="desktop-media-preset"
                class="text-input"
                style="max-width: 340px;"
                value={mediaOptPreset}
                on:change={(e) => updateMediaPreset((e.currentTarget as HTMLSelectElement).value)}
              >
                <option value="original">Original Quality (Recommended, Byte-Identical)</option>
                <option value="smaller_jpeg">Smaller JPEG (Images, Quality ~82)</option>
                <option value="resize_1920">Image Resize (Max 1920px JPEG)</option>
                <option value="heic_to_jpeg" disabled={mediaCaps ? !mediaCaps.supportsHeic : false}>
                  HEIC to JPEG Compatibility {mediaCaps && !mediaCaps.supportsHeic ? '(Unavailable on host)' : ''}
                </option>
                <option value="video_1080p" disabled={mediaCaps ? !mediaCaps.supportsVideoOptimization : false}>
                  Share-Ready 1080p Video (H.264/MP4) {mediaCaps && !mediaCaps.supportsVideoOptimization ? '(Requires FFmpeg)' : ''}
                </option>
                <option value="video_720p" disabled={mediaCaps ? !mediaCaps.supportsVideoOptimization : false}>
                  Compact 720p Video (H.264/MP4) {mediaCaps && !mediaCaps.supportsVideoOptimization ? '(Requires FFmpeg)' : ''}
                </option>
              </select>
            </div>

            {#if mediaEstimate}
              <div style="font-size:12.5px; display:flex; flex-direction:column; gap: var(--space-2xs); margin-bottom: var(--space-xs);">
                <div>
                  <strong>Estimated Output:</strong> {formatBytes(mediaEstimate.totalEstimatedBytes)}
                  (from {formatBytes(mediaEstimate.totalOriginalBytes)}
                  {#if mediaEstimate.totalReductionPercent > 0}
                   , ~{mediaEstimate.totalReductionPercent.toFixed(0)}% smaller
                  {/if})
                </div>
                {#if mediaEstimate.qualityWarning}
                  <div style="color: var(--warning-text);">! {mediaEstimate.qualityWarning}</div>
                {/if}
                {#if mediaEstimate.metadataWarning}
                  <div style="color: var(--warning-text);">! {mediaEstimate.metadataWarning}</div>
                {/if}
                <div style="color: var(--text-secondary);">Originals are never modified or overwritten; converted copies use temporary storage only.</div>
                {#each mediaEstimate.items as item (item.inputPath)}
                  <div style="display:flex; justify-content:space-between; gap: var(--space-xs); padding: var(--space-2xs) var(--space-xs); background:var(--bg-surface); border-radius: 0;">
                    <span style="overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">{item.fileName} → <code>{item.outputFormat}</code> ({item.outputResolution})</span>
                    <span class="tabular" style="white-space:nowrap;">
                      {#if !item.supported}
                        Retaining original ({item.limitationReason})
                      {:else}
                        ~{formatBytes(item.estimatedBytes)}
                      {/if}
                    </span>
                  </div>
                {/each}
              </div>
            {/if}

            {#if mediaError}
              <div style="color:var(--danger); font-size:12px; margin-bottom: var(--space-xs);">{mediaError}</div>
            {/if}

            <div style="display:flex; justify-content:flex-end; gap: var(--space-xs);">
              <button type="button" class="button primary small" disabled={mediaPreparing} on:click={confirmMediaShare}>
                {mediaPreparing ? 'Preparing…' : 'Confirm & Share'}
              </button>
            </div>
          </div>
        {/if}

        <!-- Shared Items Summary & List -->
        {#if files.length > 0 || sources.length > 0}
          <div class="shared-summary-strip">
            <span>Selected: <strong>{totalSharedFiles} items</strong> ({formatBytes(totalSharedBytes)})</span>
            <div class="shared-strip-controls">
              <div class="view-mode-toggle" role="group" aria-label="View mode">
                <button
                  type="button"
                  class="button ghost small"
                  class:active-mode={sharedViewMode === 'list'}
                  on:click={() => { sharedViewMode = 'list' }}
                  aria-pressed={sharedViewMode === 'list'}
                >
                  List
                </button>
                <button
                  type="button"
                  class="button ghost small"
                  class:active-mode={sharedViewMode === 'grid'}
                  on:click={() => { sharedViewMode = 'grid' }}
                  aria-pressed={sharedViewMode === 'grid'}
                >
                  Grid
                </button>
              </div>
              <button type="button" class="button ghost small clear-btn" on:click={clearAllShared}>
                Clear All
              </button>
            </div>
          </div>

          <div class="shared-items-list" class:shared-items-grid={sharedViewMode === 'grid'}>
            <!-- Files -->
            {#each files as f (f.id)}
              <div class="shared-item-row" class:grid-card={sharedViewMode === 'grid'}>
                {#if f.thumbSupported && !failedSharedThumbs[f.id]}
                  <button
                    type="button"
                    class="shared-thumb-btn"
                    on:click={() => openSharedPreview(f.id)}
                    title="Preview {f.name}"
                    aria-label="Preview {f.name}"
                  >
                    <img
                      src="/local-preview/shared/{f.id}/thumb"
                      alt={f.name}
                      class="shared-thumb-img"
                      loading="lazy"
                      on:error={() => { failedSharedThumbs = { ...failedSharedThumbs, [f.id]: true } }}
                    />
                  </button>
                {:else}
                  <span class="file-ext-chip">{getExt(f.name)}</span>
                {/if}
                <div class="item-details">
                  <span class="item-name" title={f.name}>{f.name}</span>
                  <span class="item-size tabular">{formatBytes(f.size)}</span>
                </div>
                <div class="shared-item-actions">
                  {#if f.previewSupported}
                    <button
                      type="button"
                      class="button ghost small preview-item-btn"
                      on:click={() => openSharedPreview(f.id)}
                      title="Preview {f.name}"
                      aria-label="Preview {f.name}"
                    >
                      Preview
                    </button>
                  {/if}
                  <button
                    type="button"
                    class="remove-item-btn"
                    on:click={() => revoke(f.id)}
                    disabled={isBusy(`revoke:${f.id}`)}
                    title="Remove file"
                    aria-label="Remove {f.name}"
                  >
                    ×
                  </button>
                </div>
              </div>
            {/each}

            <!-- Folder Sources -->
            {#each sources.filter((s) => s.kind === 'folder') as s (s.id)}
              <div class="shared-item-row folder-row" class:grid-card={sharedViewMode === 'grid'}>
                <span class="file-ext-chip folder">DIR</span>
                <div class="item-details">
                  <span class="item-name" title={s.rootName || s.name}>{s.rootName || s.name}</span>
                  <span class="item-size tabular">{s.itemCount} items, {formatBytes(s.totalBytes)}</span>
                </div>
                <button
                  type="button"
                  class="remove-item-btn"
                  on:click={() => revokeSource(s.id)}
                  disabled={isBusy(`revoke-source:${s.id}`)}
                  title="Remove folder"
                  aria-label="Remove {s.rootName || s.name}"
                >
                  ×
                </button>
              </div>
            {/each}
          </div>
        {:else}
          <div class="empty-state-compact">
            <span>No files shared yet. Choose files above to share with your phone.</span>
          </div>
        {/if}
      </div>
    </div>

    <!-- RIGHT: RECEIVE FROM PHONE (Approval Inbox & Quick Notes) -->
    <div class="workspace-column receive-column">
      <!-- Approval Inbox Card -->
      <div class="column-card inbox-card">
        <div class="card-head-row">
          <div>
            <h3>Receive from phone</h3>
          </div>
          <div style="display: flex; align-items: center; gap: var(--space-xs);">
            {#if storageStatus}
              <span class="storage-pill {storageStatus.status === 'critical' ? 'danger' : storageStatus.status === 'low' ? 'warn' : ''}" title="Available receive disk space">
                {storageStatus.available ? `${formatBytes(storageStatus.headroomBytes)} free` : 'Disk space unknown'}
              </span>
            {/if}
            <span class="count-pill">{pending.length + pendingBatches.length}</span>
          </div>
        </div>
        <p class="column-desc">Review and confirm transfer requests before files are written to disk.</p>

        <div class="inbox-requests-list">
          {#each pending as u (u.id)}
            <div class="inbox-request-item" class:storage-blocked={u.storageFits === false}>
              <div class="request-device">
                <span class="request-device-icon" aria-hidden="true">{u.trustedDevice ? 'P' : 'P'}</span>
                <div class="request-device-text">
                  <strong>{u.deviceName || (u.trustedDevice ? 'Trusted Device' : 'QR Session')}</strong>
                  <span class="request-device-status">
                    {u.trustedDevice ? 'Paired Device' : 'QR Session'} ·
                    <span class="sender-trust-pill {u.trustedDevice ? 'trusted' : 'unpaired'}">{u.trustedDevice ? 'Trusted' : 'Unpaired'}</span>
                  </span>
                </div>
              </div>
              <div class="request-info">
                {#if pendingThumbUrls[`u:${u.id}`]}
                  <img src={pendingThumbUrls[`u:${u.id}`]} alt={u.name} class="inbox-thumb-preview" />
                {/if}
                <strong title={u.name}>{u.name}</strong>
                <span class="tabular">
                  {formatBytes(u.size)}, Pending Approval
                  {#if u.storageFits === false}
                   , <strong class="storage-warn-inline">Insufficient disk space</strong>
                  {:else if storageStatus?.available}
                   , Fits on disk
                  {/if}
                </span>
                {#if u.approvalReason}
                  <span class="approval-reason-hint">{u.approvalReason}</span>
                {/if}
                {#if u.storageWarning}
                  <span class="storage-warn-inline">{u.storageWarning}</span>
                {/if}
              </div>
              <div class="request-actions">
                <button
                  type="button"
                  class="button success small"
                  on:click={() => decide(u, true)}
                  disabled={isBusy(`approve:${u.id}`) || u.storageFits === false}
                >
                  Approve
                </button>
                <button
                  type="button"
                  class="button danger small"
                  on:click={() => decide(u, false)}
                  disabled={isBusy(`reject:${u.id}`)}
                >
                  Reject
                </button>
              </div>
            </div>
          {/each}

          {#each pendingBatches as b (b.id)}
            <div class="inbox-request-item batch-item" class:storage-blocked={b.storageFits === false}>
              <div class="request-device">
                <span class="request-device-icon" aria-hidden="true">{b.trustedDevice ? 'P' : 'P'}</span>
                <div class="request-device-text">
                  <strong>{b.deviceName || (b.trustedDevice ? 'Trusted Device' : 'QR Session')}</strong>
                  <span class="request-device-status">
                    {b.trustedDevice ? 'Paired Device' : 'QR Session'} ·
                    <span class="sender-trust-pill {b.trustedDevice ? 'trusted' : 'unpaired'}">{b.trustedDevice ? 'Trusted' : 'Unpaired'}</span>
                  </span>
                </div>
              </div>
              <div class="request-info">
                <strong title={batchName(b)}>Batch: {batchName(b)}</strong>
                {#if b.items.some((it) => pendingThumbUrls[`b:${b.id}:${it.id}`])}
                  <div class="inbox-thumb-strip">
                    {#each b.items.slice(0, 4) as it (it.id)}
                      {#if pendingThumbUrls[`b:${b.id}:${it.id}`]}
                        <img src={pendingThumbUrls[`b:${b.id}:${it.id}`]} alt={it.displayName} class="inbox-thumb-mini" title={it.displayName} />
                      {/if}
                    {/each}
                  </div>
                {/if}
                <span class="tabular">
                  {formatBytes(b.declaredTotalBytes)}, {b.totalItemCount} files
                  {#if b.storageFits === false}
                   , <strong class="storage-warn-inline">Exceeds free disk space</strong>
                  {:else if storageStatus?.available}
                   , Fits on disk
                  {/if}
                </span>
                {#if b.duplicateCount && b.duplicateCount > 0}
                  <span class="approval-reason-hint">
                    {b.duplicateCount} {b.duplicateCount === 1 ? 'file already exists' : 'files already exist'} identically on disk
                  </span>
                {/if}
                {#if b.approvalReason}
                  <span class="approval-reason-hint">{b.approvalReason}</span>
                {/if}
                {#if b.storageWarning}
                  <span class="storage-warn-inline">{b.storageWarning}</span>
                {/if}
              </div>
              <div class="request-actions">
                {#if (b.duplicateCount && b.duplicateCount > 0) || b.conflictPolicy === 'ask'}
                  <button
                    type="button"
                    class="button success small"
                    on:click={() => decideBatchWithPolicy(b, 'skip_identical')}
                    disabled={isBusy(`approve-batch:${b.id}`) || b.storageFits === false}
                  >
                    Skip Duplicates
                  </button>
                  <button
                    type="button"
                    class="button secondary small"
                    on:click={() => decideBatchWithPolicy(b, 'keep_both')}
                    disabled={isBusy(`approve-batch:${b.id}`) || b.storageFits === false}
                  >
                    Keep Both
                  </button>
                  <button
                    type="button"
                    class="button ghost small"
                    on:click={() => decideBatchWithPolicy(b, 'overwrite')}
                    disabled={isBusy(`approve-batch:${b.id}`) || b.storageFits === false}
                  >
                    Overwrite
                  </button>
                {:else}
                  <button
                    type="button"
                    class="button success small"
                    on:click={() => decideBatch(b, true)}
                    disabled={isBusy(`approve-batch:${b.id}`) || b.storageFits === false}
                  >
                    Approve
                  </button>
                {/if}
                <button
                  type="button"
                  class="button danger small"
                  on:click={() => decideBatch(b, false)}
                  disabled={isBusy(`reject-batch:${b.id}`)}
                >
                  Reject
                </button>
              </div>
            </div>
          {/each}

          {#if pending.length === 0 && pendingBatches.length === 0}
            <div class="empty-state-compact">
              <div class="empty-icon-shield"></div>
              <span>No pending requests. Incoming transfers will ask for your approval here.</span>
            </div>
          {/if}
        </div>
      </div>

      <!-- Quick Text & Links Card -->
      <div class="column-card notes-card">
        <div class="card-head-row">
          <div>
            <h3>Notes & Clipboard</h3>
          </div>
          <div style="display:flex; align-items:center; gap: var(--space-2xs); flex-wrap:wrap;">
            {#if clipboardStatus}
              <button
                type="button"
                class="button {clipboardStatus.enabled && !clipboardStatus.paused ? 'secondary' : 'ghost'} small"
                on:click={toggleClipboardSyncAction}
                title="Opt-in automatic UTF-8 clipboard sync with paired trusted devices (64 KiB max, never saved to history)"
              >
                {clipboardStatus.enabled ? 'Auto-Clipboard: On' : 'Auto-Clipboard: Off'}
              </button>
              {#if clipboardStatus.enabled}
                <button
                  type="button"
                  class="button ghost small"
                  on:click={toggleClipboardPauseAction}
                >
                  {clipboardStatus.paused ? 'Resume' : 'Pause'}
                </button>
              {/if}
            {/if}
            {#if textMessages.length > 0}
              <button type="button" class="button ghost small clear-btn" on:click={clearTextAction}>
                Clear
              </button>
            {/if}
          </div>
        </div>

        <div class="quick-text-widget">
          <div class="text-compose-box">
            <textarea
              class="text-input notes-textarea"
              placeholder={sessions.length ? 'Type a note or paste a link to share with your phone… (Enter to send)' : 'Start a session above to send notes to your phone.'}
              bind:value={textInput}
              maxlength="65536"
              disabled={!sessions.length}
              on:keydown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault()
                  sendTextAction()
                }
              }}
            ></textarea>
            <div class="compose-bar">
              <span class="char-count tabular">{textInput.length} / 65536</span>
              <button
                type="button"
                class="button primary small"
                on:click={sendTextAction}
                disabled={!textInput.trim() || sendingText || !sessions.length}
              >
                {sendingText ? 'Sending…' : 'Send'}
              </button>
            </div>
          </div>

          <!-- Message Feed -->
          {#if textMessages.length > 0}
            <div class="notes-feed">
              {#each [...textMessages].reverse() as msg (msg.id)}
                <div class="note-bubble {msg.sender}">
                  <div class="note-head">
                    <span class="note-sender">{msg.sender === 'desktop' ? 'PC (Desktop)' : 'Phone'}</span>
                    <span class="note-time tabular">{fmtTime(msg.createdAt)}</span>
                  </div>
                  <div class="note-content">{msg.content}</div>
                  <div class="note-actions">
                    <button
                      type="button"
                      class="mini-action-btn"
                      on:click={() => { copyTextToClipboard(msg.content); showToast('Copied note', 'info'); }}
                    >
                      Copy
                    </button>
                    {#if msg.isLink && msg.url}
                      <button
                        type="button"
                        class="mini-action-btn link"
                        on:click={() => { if (msg.url) openExternalURL(msg.url) }}
                      >
                        Open Link </button>
                    {/if}
                  </div>
                </div>
              {/each}
            </div>
          {:else}
            <div class="notes-empty">
              
              <p class="notes-empty-text">
                {sessions.length
                  ? 'No notes or links shared yet. Send one above, or send one from your phone.'
                  : 'Start a session above to exchange notes and links with your phone.'}
              </p>
            </div>
          {/if}
        </div>
      </div>
    </div>
  </div>

  <!-- 4. RECENT ACTIVITY STRIP (Bottom Preview) -->
  <section class="recent-strip-card">
    <div class="strip-header">
      <div>
        <h4>Recent Transfers</h4>
        <p>Latest files transferred during this session</p>
      </div>
      <button type="button" class="button ghost small" on:click={goToHistory}>
        View full transfer history
      </button>
    </div>

    <div class="strip-items-grid">
      {#each [...uploads.filter((u) => !activeUpload(u)), ...downloads.filter((d) => !activeDownload(d))].slice(-3).reverse() as item (item.id)}
        <div class="strip-row">
          <span class="strip-icon">{'fileId' in item ? '' : 'P'}</span>
          <div class="strip-info">
            <span class="strip-name" title={item.name}>{item.name}</span>
            <span class="strip-meta tabular">
              {formatBytes('fileId' in item ? item.written : item.uploaded)}, {item.state}
            </span>
          </div>
          {#if item.state === 'completed' && !('fileId' in item)}
            <button
              type="button"
              class="button ghost small"
              style="padding: var(--space-3xs) var(--space-2xs); font-size: 11px;"
              on:click={handleOpenDownloadFolder}
            >
              Show
            </button>
          {/if}
        </div>
      {:else}
        <div class="empty-strip">No completed transfers yet in this session.</div>
      {/each}
    </div>
  </section>
</div>

<FilePreviewModal
  isOpen={previewOpen}
  loading={previewLoading}
  preview={previewData}
  error={previewError}
  canPrev={previewIndex > 0}
  canNext={previewIndex >= 0 && previewIndex + 1 < previewableFiles.length}
  onPrev={() => stepSharedPreview(-1)}
  onNext={() => stepSharedPreview(1)}
  onClose={() => { previewOpen = false }}
/>

<style>
  .personal-view-container {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    width: 100%;
  }

  /* 1. HERO CONNECTION HUB */
  .connection-hub-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-lg) var(--space-lg);
    transition: border-color var(--duration-fast, 150ms) ease;
  }

  .connection-hub-card.active-session {
    border-color: var(--accent-border);
    background: linear-gradient(180deg, var(--bg-surface) 0%, var(--accent-subtle) 100%);
  }

  .hub-inactive-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 280px;
    gap: var(--space-lg);
    align-items: center;
  }

  .hub-pill-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    margin-bottom: var(--space-sm);
    flex-wrap: wrap;
  }

  .hub-status-chip {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2xs);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    font-size: 12px;
    font-weight: 500;
  }

  .hub-status-chip.ready {
    background: var(--accent-subtle);
    color: var(--accent);
  }

  .hub-status-chip.online {
    background: var(--success-subtle);
    color: var(--success);
  }

  .hub-status-chip.disconnected {
    background: var(--danger-subtle);
    color: var(--danger-text);
  }

  .hub-status-chip.warning {
    background: var(--warning-subtle);
    color: var(--warning-text);
  }

  .hub-status-chip.scanning {
    background: var(--bg-surface-elevated);
    color: var(--text-muted);
  }

  .chip-pulse {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: currentColor;
  }

  .chip-pulse.active {
    box-shadow: none;
  }

  .chip-pulse.off {
    background: var(--danger-text);
  }

  .chip-pulse.warn {
    background: var(--warning-text);
  }

  .chip-spinner {
    width: 8px;
    height: 8px;
    border: 1.5px solid var(--border-default);
    border-top-color: var(--accent);
    border-radius: 50%;
    animation: spin 0.8s linear infinite;
  }

  .hub-refresh-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 26px;
    border-radius: 0;
    border: 1px solid var(--border-default);
    background: var(--bg-surface);
    color: var(--text-secondary);
    cursor: pointer;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
    padding: 0;
  }

  .hub-refresh-btn:hover:not(:disabled) {
    background: var(--bg-surface-hover);
    color: var(--text-primary);
    border-color: var(--border-strong);
  }

  .hub-refresh-btn:focus-visible {
    outline: 2px solid var(--focus-ring);
    outline-offset: 1px;
  }

  .hub-refresh-btn.spinning svg {
    animation: spin 0.8s linear infinite;
  }

  @keyframes spin {
    to { transform: rotate(360deg); }
  }

  .hub-fallback-hint {
    margin: calc(var(--space-2xs) * -1) 0 var(--space-sm);
    font-size: 12px;
    line-height: 1.4;
    color: var(--warning-text);
    background: var(--warning-subtle);
    padding: var(--space-2xs) var(--space-sm);
    border-radius: 0;
    border: 1px solid var(--warning-border);
  }

  .hub-network-chip {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2xs);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    font-size: 12px;
    font-weight: 500;
    background: var(--bg-surface-elevated);
    color: var(--text-secondary);
  }

  .hub-heading {
    margin: 0 0 var(--space-xs);
    font-size: 22px;
    font-weight: 500;
    letter-spacing: -0.02em;
    color: var(--text-primary);
  }

  .hub-desc {
    margin: 0 0 var(--space-md);
    font-size: 13.5px;
    line-height: 1.5;
    color: var(--text-secondary);
    max-width: 620px;
  }

  .hub-network-selector-row {
    display: flex;
    align-items: center;
    gap: var(--space-md);
    flex-wrap: wrap;
  }

  .network-select-wrap {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    font-size: 12.5px;
  }

  .details-toggle-btn {
    background: transparent;
    border: none;
    font-size: 12px;
    font-weight: 500;
    color: var(--accent);
    cursor: pointer;
    padding: var(--space-2xs) 0;
  }

  .network-details-drawer {
    margin-top: var(--space-sm);
    padding: var(--space-sm) var(--space-md);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
  }

  .details-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
    gap: var(--space-xs) var(--space-md);
    margin: 0;
  }

  .details-grid dt {
    font-size: 11px;
    font-weight: 500;
    color: var(--text-muted);
    text-transform: none;
  }

  .details-grid dd {
    margin: var(--space-3xs) 0 0;
    font-size: 12.5px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .hub-action-box {
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    padding: var(--space-lg) var(--space-md);
  }

  .action-icon-circle {
    width: 52px;
    height: 52px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
  }

  .hub-action-tip {
    font-size: 11px;
    color: var(--text-muted);
  }

  /* ACTIVE CONNECTION GRID */
  .hub-active-grid {
    display: grid;
    grid-template-columns: 190px minmax(0, 1fr);
    gap: var(--space-lg);
    align-items: center;
  }

  .hub-qr-col {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-xs);
  }

  .qr-frame-box {
    width: 170px;
    height: 170px;
    background: var(--color-paper);
    padding: var(--space-xs);
    border-radius: 0;
    border: 2px solid var(--border-base);
    box-shadow: none;
    position: relative;
    display: flex;
    align-items: center;
    justify-content: center;
  }

  .active-qr-img {
    width: 100%;
    height: 100%;
    object-fit: contain;
    border-radius: 0;
  }

  .qr-loading {
    font-size: 11px;
    color: var(--text-muted);
    text-align: center;
  }

  .qr-corner {
    position: absolute;
    width: 14px;
    height: 14px;
    border-color: var(--accent);
    border-style: solid;
    pointer-events: none;
  }

  .qr-corner.top-left { top: -2px; left: -2px; border-width: 3px 0 0 3px; border-top-left-radius: 6px; }
  .qr-corner.top-right { top: -2px; right: -2px; border-width: 3px 3px 0 0; border-top-right-radius: 6px; }
  .qr-corner.bottom-left { bottom: -2px; left: -2px; border-width: 0 0 3px 3px; border-bottom-left-radius: 6px; }
  .qr-corner.bottom-right { bottom: -2px; right: -2px; border-width: 0 3px 3px 0; border-bottom-right-radius: 6px; }

  .qr-caption {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--text-secondary);
  }

  .active-status-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: var(--space-xs);
  }

  .active-heading {
    margin: 0 0 var(--space-2xs);
    font-size: 20px;
    font-weight: 500;
  }

  .active-instructions {
    margin: 0 0 var(--space-sm);
    font-size: 13px;
    line-height: 1.5;
    color: var(--text-secondary);
  }

  .active-url-box {
    display: flex;
    align-items: center;
    justify-content: space-between;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-xs) var(--space-sm);
    margin-bottom: var(--space-md);
  }

  .url-text {
    font-family: var(--font-ui);
    font-size: 14px;
    font-weight: 500;
    color: var(--accent);
  }

  .active-controls-row {
    display: flex;
    gap: var(--space-sm);
  }

  /* 2. ACTIVE TRANSFERS DOCK */
  .active-transfers-dock {
    background: var(--bg-surface);
    border: 1.5px solid var(--accent);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
    animation: fadeIn 150ms ease;
  }

  .dock-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .dock-title-group {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
  }

  .dock-pulse {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--accent);
    box-shadow: none;
  }

  .dock-title-group h4 {
    margin: 0;
    font-size: 15px;
    font-weight: 500;
  }

  .dock-badge {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--accent);
    background: var(--accent-subtle);
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
  }

  .dock-cards-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .transfer-card {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-sm) var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .transfer-card-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .transfer-direction-badge {
    font-size: 11px;
    font-weight: 500;
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
    text-transform: none;
  }

  .transfer-direction-badge.outgoing {
    background: var(--accent-subtle);
    color: var(--accent);
  }

  .transfer-direction-badge.incoming {
    background: var(--success-subtle);
    color: var(--success);
  }

  .transfer-meta-rate {
    font-size: 12px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .transfer-filename-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: var(--space-sm);
  }

  .transfer-name {
    font-size: 13.5px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .transfer-percent {
    font-size: 13px;
    font-weight: 500;
    color: var(--accent);
  }

  .transfer-card-footer {
    display: flex;
    justify-content: space-between;
    font-size: 11.5px;
    color: var(--text-secondary);
  }

  .cancel-text-btn {
    background: transparent;
    border: none;
    font-size: 11.5px;
    font-weight: 500;
    color: var(--danger);
    cursor: pointer;
  }

  .cancel-text-btn:hover {
    text-decoration: underline;
  }

  /* 3. TWO-COLUMN WORKSPACE */
  .transfer-workspace-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: var(--space-md);
    align-items: stretch;
  }

  /* Columns are peers: their bottom edges land on the same line. */
  .workspace-column {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    min-width: 0;
  }

  /* A column holding a single card grows that card, so both columns end level. */
  .workspace-column > .column-card:only-child {
    flex: 1 1 auto;
  }

  @media (max-width: 900px) {
    .transfer-workspace-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .column-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .card-head-row {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
  }

  .eyebrow-accent {
    font-size: 11px;
    font-weight: 500;
    color: var(--accent);
    text-transform: none;
    letter-spacing: normal;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .eyebrow-blue {
    font-size: 11px;
    font-weight: 500;
    color: var(--accent);
    text-transform: none;
    letter-spacing: normal;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .eyebrow-neutral {
    font-size: 11px;
    font-weight: 500;
    color: var(--text-muted);
    text-transform: none;
    letter-spacing: normal;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .card-head-row h3 {
    margin: 0;
    font-size: 17px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .count-pill {
    font-size: 12px;
    font-weight: 500;
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    color: var(--text-secondary);
  }

  .column-desc {
    margin: 0;
    font-size: 12.5px;
    color: var(--text-secondary);
    line-height: 1.4;
  }

  /* DROP ZONE INTERACTIVE */
  .drop-zone-interactive {
    border: 1.5px dashed var(--accent);
    background: var(--accent-subtle);
    border-radius: 0;
    padding: var(--space-md) var(--space-md);
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    flex: 1 1 auto;
    text-align: center;
    gap: var(--space-xs);
    transition: background var(--duration-fast, 150ms) ease;
  }

  .drop-zone-interactive:hover {
    background: var(--bg-surface-hover);
  }

  .drop-zone-icon {
    width: 40px;
    height: 40px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
  }

  .drop-zone-text strong {
    font-size: 13.5px;
    display: block;
    color: var(--text-primary);
  }

  .drop-zone-text span {
    font-size: 11.5px;
    color: var(--text-muted);
  }

  .drop-zone-btn-row {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-xs);
    margin-top: var(--space-2xs);
  }

  .shared-summary-strip {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border-radius: 0;
    font-size: 12px;
    color: var(--text-secondary);
  }

  .clear-btn {
    padding: var(--space-3xs) var(--space-xs);
    font-size: 11px;
  }

  .shared-items-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
    max-height: 240px;
    overflow-y: auto;
  }

  .shared-item-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
  }

  .file-ext-chip {
    font-size: 10px;
    font-weight: 500;
    padding: var(--space-3xs) var(--space-2xs);
    border-radius: 0;
    background: var(--accent-subtle);
    color: var(--accent);
    font-family: var(--font-ui);
  }

  .file-ext-chip.folder {
    background: var(--warning-subtle);
    color: var(--warning);
  }

  .item-details {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .item-name {
    font-size: 12.5px;
    font-weight: 500;
    color: var(--text-primary);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .item-size {
    font-size: 11px;
    color: var(--text-muted);
  }

  .remove-item-btn {
    background: transparent;
    border: none;
    font-size: 18px;
    color: var(--text-muted);
    cursor: pointer;
    line-height: 1;
    padding: var(--space-3xs) var(--space-2xs);
    border-radius: 0;
  }

  .remove-item-btn:hover {
    color: var(--danger);
    background: var(--danger-subtle);
  }

  /* INBOX & REQUESTS */
  .inbox-requests-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .inbox-request-item {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-xs) var(--space-sm);
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
  }

  .request-device {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    flex: 1 1 150px;
    min-width: 0;
  }

  .request-device-icon {
    width: 30px;
    height: 30px;
    flex: 0 0 30px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 15px;
  }

  .request-device-text {
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .request-device-text strong {
    font-size: 12px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .request-device-status {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-2xs);
    font-size: 10.5px;
    color: var(--text-secondary);
  }

  .request-info {
    flex: 2 1 180px;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .request-info strong {
    font-size: 13px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .request-info span {
    font-size: 11.5px;
    color: var(--text-secondary);
  }

  .request-actions {
    display: flex;
    gap: var(--space-2xs);
    margin-left: auto;
  }

  .storage-pill {
    font-size: 11px;
    font-weight: 500;
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    color: var(--text-secondary);
  }

  .storage-pill.warn {
    color: var(--warning-text, var(--color-warning));
    border-color: var(--warning, var(--color-warning));
  }

  .storage-pill.danger {
    color: var(--danger-text, var(--color-error));
    border-color: var(--danger, var(--color-error));
  }

  .inbox-request-item.storage-blocked {
    border-color: var(--danger, var(--color-error));
  }

  .storage-warn-inline {
    color: var(--danger-text, var(--color-error));
    font-weight: 500;
  }

  .empty-state-compact {
    padding: var(--space-md);
    text-align: center;
    background: var(--bg-surface-elevated);
    border-radius: 0;
    font-size: 12.5px;
    color: var(--text-muted);
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-2xs);
  }

  .empty-icon-shield {
    width: 28px;
    height: 28px;
    border-radius: 50%;
    background: var(--success-subtle);
    color: var(--success);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 14px;
    font-weight: 500;
  }

  /* QUICK TEXT / NOTES */
  .quick-text-widget {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .text-compose-box {
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
  }

  .notes-textarea {
    resize: vertical;
    min-height: 54px;
    font-size: 12.5px;
    font-family: var(--font-ui);
    padding: var(--space-xs) var(--space-xs);
  }

  .compose-bar {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .char-count {
    font-size: 11px;
    color: var(--text-muted);
  }

  .notes-feed {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
    max-height: 160px;
    overflow-y: auto;
    padding-right: var(--space-2xs);
  }

  .note-bubble {
    padding: var(--space-xs) var(--space-sm);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
  }

  .note-bubble.phone {
    border-left: 0; box-shadow: inset 2px 0 var(--accent);
  }

  .note-bubble.desktop {
    border-left: 0; box-shadow: inset 2px 0 var(--border-strong);
  }

  .note-bubble.phone .note-sender {
    color: var(--accent);
  }

  .notes-empty {
    padding: var(--space-sm) var(--space-xs);
    text-align: center;
    background: var(--bg-surface-elevated);
    border-radius: 0;
    border: 1px dashed var(--border-subtle);
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-2xs);
  }

  .notes-empty-icon {
    font-size: 15px;
    opacity: 0.75;
  }

  .notes-empty-text {
    margin: 0;
    font-size: 0.75rem;
    color: var(--text-muted);
    line-height: 1.4;
  }

  .note-head {
    display: flex;
    justify-content: space-between;
    font-size: 10.5px;
    color: var(--text-muted);
  }

  .note-sender {
    font-weight: 500;
    text-transform: capitalize;
  }

  .note-content {
    font-size: 12.5px;
    line-height: 1.4;
    word-break: break-word;
  }

  .note-actions {
    display: flex;
    gap: var(--space-xs);
    margin-top: var(--space-3xs);
  }

  .mini-action-btn {
    background: transparent;
    border: none;
    font-size: 11px;
    color: var(--accent);
    cursor: pointer;
    padding: 0;
  }

  .mini-action-btn:hover {
    text-decoration: underline;
  }

  /* 4. RECENT ACTIVITY STRIP */
  .recent-strip-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .strip-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .strip-header h4 {
    margin: 0;
    font-size: 14.5px;
    font-weight: 500;
  }

  .strip-header p {
    margin: var(--space-3xs) 0 0;
    font-size: 12px;
    color: var(--text-secondary);
  }

  .strip-items-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: var(--space-xs);
  }

  .strip-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border-radius: 0;
    border: 1px solid var(--border-subtle);
  }

  .strip-icon {
    font-size: 14px;
    color: var(--accent);
    font-weight: 500;
  }

  .strip-info {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .strip-name {
    font-size: 12px;
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .strip-meta {
    font-size: 11px;
    color: var(--text-muted);
  }

  .empty-strip {
    font-size: 12px;
    color: var(--text-muted);
    font-style: italic;
    padding: var(--space-2xs) 0;
  }

  .visibility-switcher-box {
    margin-top: var(--space-xs);
    padding: var(--space-xs) var(--space-sm);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .visibility-switcher-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-xs);
  }

  .visibility-lbl {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--text-secondary);
    text-transform: none;
    letter-spacing: normal;
  }

  .visibility-countdown {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--accent);
    background: var(--accent-subtle);
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
  }

  .visibility-pills-row {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2xs);
  }

  .vis-pill {
    border: 1px solid var(--border-base);
    background: var(--bg-surface);
    color: var(--text-secondary);
    font-size: 12px;
    font-weight: 500;
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    cursor: pointer;
  }

  .vis-pill.active {
    background: var(--accent);
    color: var(--color-paper);
    border-color: var(--accent);
  }

  .visibility-help {
    font-size: 11.5px;
    color: var(--text-muted);
    line-height: 1.4;
  }

  .sender-trust-pill {
    display: inline-flex;
    align-items: center;
    flex-shrink: 0;
    white-space: nowrap;
    font-size: 10.5px;
    font-weight: 500;
    line-height: 1.4;
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
  }

  .sender-trust-pill.trusted {
    background: var(--accent-subtle);
    color: var(--accent);
  }

  /* Do not use the bare `qr` class: global style.css .qr is a 146px QR image box. */
  .sender-trust-pill.unpaired {
    background: var(--bg-surface-elevated);
    color: var(--text-secondary);
    border: 1px solid var(--border-base);
  }

  .approval-reason-hint {
    font-size: 11.5px;
    color: var(--text-secondary);
  }

  .short-code-block {
    margin-top: var(--space-xs);
    width: 100%;
    padding: var(--space-xs) var(--space-xs);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-2xs);
  }

  .short-code-head {
    width: 100%;
    display: flex;
    justify-content: space-between;
    align-items: center;
    font-size: 11px;
    font-weight: 500;
    color: var(--text-muted);
  }

  .short-code-ttl {
    color: var(--accent);
    font-weight: 500;
  }

  .short-code-state {
    color: var(--danger-text);
    font-weight: 500;
  }

  .short-code-value {
    font-size: 20px;
    font-weight: 800;
    letter-spacing: normal;
    color: var(--text-primary);
  }

  .short-code-actions {
    display: flex;
    gap: var(--space-2xs);
  }

  .shared-strip-controls {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
  }

  .view-mode-toggle {
    display: inline-flex;
    gap: var(--space-2xs);
  }

  .view-mode-toggle .active-mode {
    background: var(--accent-subtle);
    color: var(--accent);
    border-color: var(--accent);
  }

  .shared-items-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: var(--space-xs);
    max-height: 320px;
  }

  .shared-item-row.grid-card {
    flex-direction: column;
    align-items: stretch;
    padding: var(--space-xs);
    gap: var(--space-xs);
  }

  .shared-thumb-btn {
    padding: 0;
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    background: var(--bg-surface);
    overflow: hidden;
    cursor: pointer;
    flex-shrink: 0;
    display: flex;
    align-items: center;
    justify-content: center;
  }

  .shared-item-row:not(.grid-card) .shared-thumb-btn {
    width: 38px;
    height: 38px;
  }

  .shared-item-row.grid-card .shared-thumb-btn {
    width: 100%;
    height: 104px;
  }

  .shared-thumb-img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }

  .shared-item-actions {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-2xs);
  }

  .preview-item-btn {
    padding: var(--space-3xs) var(--space-xs);
    font-size: 11px;
  }

  .inbox-thumb-preview {
    width: 72px;
    height: 72px;
    object-fit: cover;
    border-radius: 0;
    border: 1px solid var(--border-subtle);
    margin-bottom: var(--space-2xs);
  }

  .inbox-thumb-strip {
    display: flex;
    gap: var(--space-2xs);
    margin: var(--space-2xs) 0 var(--space-2xs);
    flex-wrap: wrap;
  }

  .inbox-thumb-mini {
    width: 44px;
    height: 44px;
    object-fit: cover;
    border-radius: 0;
    border: 1px solid var(--border-subtle);
  }

  .batch-queue-items {
    margin-top: var(--space-xs);
    padding-top: var(--space-xs);
    border-top: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
    max-height: 220px;
    overflow-y: auto;
  }

  .batch-queue-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    background: var(--surface-subtle, color-mix(in oklab, var(--color-muted) 6%, transparent));
    font-size: 12px;
  }

  .queue-drag-handle {
    cursor: grab;
    opacity: 0.55;
    user-select: none;
  }

  .queue-item-name {
    flex: 1 1 auto;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-weight: 500;
  }

  .queue-item-meta {
    opacity: 0.72;
    font-size: 11px;
    white-space: nowrap;
  }

  .queue-item-actions {
    display: inline-flex;
    gap: var(--space-2xs);
  }

  @keyframes fadeIn {
    from { opacity: 0; }
    to { opacity: 1; }
  }

  @media (prefers-reduced-motion: reduce) {
    .active-transfers-dock {
      animation: none !important;
    }
  }
</style>
