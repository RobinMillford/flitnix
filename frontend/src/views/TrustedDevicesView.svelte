<script lang="ts">
  import { onMount } from 'svelte'
  import type { devices, sync } from '../../wailsjs/go/models'
  import {
    ListWatchFolders, PickWatchFolderDirectory, AddWatchFolder,
    PauseWatchFolder, ResumeWatchFolder, SetWatchFolderEnabled,
    SetWatchFolderTwoWayDelete, RemoveWatchFolder, SyncWatchFolderNow,
    PingConnectedDevices
  } from '../../wailsjs/go/main/App.js'
  import { fmtTime } from '../utils'
  import ConfirmModal from '../components/ConfirmModal.svelte'

  export let trustedDevices: devices.Device[] = []
  export let loadingDevices: boolean = false
  export let pairingStatus: devices.PairingStatusView | null = null
  export let pairingActionLoading: boolean = false
  export let rearmingLoading: boolean = false

  export let loadTrustedDevices: () => void = () => {}
  export let removeDeviceAction: (id: string) => void = () => {}
  export let setDeviceAutoApproveAction: (id: string, auto: boolean) => void = () => {}
  export let setDevicePolicyAction: (id: string, policy: devices.DevicePolicy) => void = () => {}
  export let approvePairingAction: (ip: string) => void = () => {}
  export let denyPairingAction: (ip: string) => void = () => {}
  export let reArmPairingAction: () => void = () => {}
  export let showToast: (msg: string, type?: any) => void = () => {}
  export let watchFoldersRevision: number = 0

  let deviceToRevoke: devices.Device | null = null
  let confirmRevokeOpen: boolean = false

  let watchFolders: sync.WatchFolder[] = []
  let wfName: string = ''
  let wfPath: string = ''
  let wfPeerDeviceId: string = ''
  let wfPeerAddress: string = ''
  let wfDirection: 'one_way_send' | 'one_way_receive' | 'two_way' = 'one_way_send'
  let wfTwoWayDelete: boolean = false
  let wfError: string = ''
  let wfBusy: boolean = false

  async function refreshWatchFolders() {
    try {
      watchFolders = (await ListWatchFolders()) || []
    } catch {
      // ignore outside Wails
    }
  }

  $: if (watchFoldersRevision >= 0) {
    refreshWatchFolders()
  }

  onMount(() => {
    refreshWatchFolders()
  })

  async function pickWatchFolder() {
    wfError = ''
    try {
      const dir = await PickWatchFolderDirectory()
      if (dir) {
        wfPath = dir
        if (!wfName.trim()) {
          const seg = dir.replace(/\\/g, '/').split('/').filter(Boolean).pop()
          if (seg) wfName = seg
        }
      }
    } catch (err: any) {
      wfError = err?.message || String(err)
    }
  }

  async function addWatchFolderAction() {
    wfError = ''
    if (!wfPath.trim() || !wfPeerDeviceId.trim()) {
      wfError = 'Select a folder and a trusted peer device with Auto-Approve enabled.'
      return
    }
    wfBusy = true
    try {
      await AddWatchFolder({
        name: wfName.trim(),
        localPath: wfPath.trim(),
        peerDeviceId: wfPeerDeviceId.trim(),
        peerAddress: wfPeerAddress.trim(),
        direction: wfDirection,
        enabled: true,
        twoWayDeleteAuthorized: wfDirection === 'two_way' && wfTwoWayDelete
      })
      wfName = ''
      wfPath = ''
      wfPeerAddress = ''
      wfTwoWayDelete = false
      await refreshWatchFolders()
      showToast('Watch folder added', 'success')
    } catch (err: any) {
      wfError = err?.message || String(err)
    } finally {
      wfBusy = false
    }
  }

  async function toggleWatchPause(wf: sync.WatchFolder) {
    try {
      if (wf.paused) await ResumeWatchFolder(wf.id)
      else await PauseWatchFolder(wf.id)
      await refreshWatchFolders()
    } catch (err: any) {
      wfError = err?.message || String(err)
    }
  }

  async function toggleWatchEnabled(wf: sync.WatchFolder) {
    try {
      await SetWatchFolderEnabled(wf.id, !wf.enabled)
      await refreshWatchFolders()
    } catch (err: any) {
      wfError = err?.message || String(err)
    }
  }

  async function syncWatchNow(wf: sync.WatchFolder) {
    wfError = ''
    try {
      await SyncWatchFolderNow(wf.id)
      await refreshWatchFolders()
      showToast(`Synchronized "${wf.name}"`, 'success')
    } catch (err: any) {
      wfError = err?.message || String(err)
      await refreshWatchFolders()
    }
  }

  async function removeWatch(wf: sync.WatchFolder) {
    try {
      await RemoveWatchFolder(wf.id)
      await refreshWatchFolders()
      showToast(`Removed watch folder "${wf.name}"`, 'info')
    } catch (err: any) {
      wfError = err?.message || String(err)
    }
  }

  function requestRevoke(d: devices.Device) {
    deviceToRevoke = d
    confirmRevokeOpen = true
  }

  function confirmRevoke() {
    if (deviceToRevoke) {
      removeDeviceAction(deviceToRevoke.id)
      showToast(`Revoked trust for ${deviceToRevoke.name}`, 'info')
      deviceToRevoke = null
    }
  }

  function formatKeyFingerprint(pk: string): string {
    if (!pk) return 'Ed25519'
    return `ed25519:${pk.slice(0, 8)}…${pk.slice(-4)}`
  }

  function effectiveMaxBytes(d: devices.Device): number {
    if (d.maxAutoApproveBytes === undefined || d.maxAutoApproveBytes === 0) {
      return 100 * 1024 * 1024
    }
    return d.maxAutoApproveBytes
  }

  function updatePolicy(d: devices.Device, patch: Partial<devices.DevicePolicy>) {
    setDevicePolicyAction(d.id, {
      autoApprove: patch.autoApprove ?? d.autoApprove,
      maxAutoApproveBytes: patch.maxAutoApproveBytes ?? (d.maxAutoApproveBytes ?? 0),
      allowExecutables: patch.allowExecutables ?? !!d.allowExecutables,
      allowScripts: patch.allowScripts ?? !!d.allowScripts
    })
  }
</script>

<div class="devices-view-container">
  <!-- PENDING PAIRING NOTIFICATION (If a phone is currently requesting pairing) -->
  {#if pairingStatus?.requiresApproval}
    <div class="pairing-alert-banner">
      <div class="alert-icon-box"></div>
      <div class="alert-text-col">
        <strong>Incoming Pairing Request</strong>
        <p>A mobile device <code>{pairingStatus.deviceName || pairingStatus.clientId || 'Mobile Device'}</code> is requesting to pair cryptographically (Code: <strong>{pairingStatus.sas || '---'}</strong>).</p>
      </div>
      <div class="alert-actions-row">
        <button
          type="button"
          class="button success small"
          on:click={() => approvePairingAction(pairingStatus?.requestId || '')}
          disabled={pairingActionLoading}
        >
          {pairingActionLoading ? 'Approving…' : 'Approve Pairing'}
        </button>
        <button
          type="button"
          class="button danger small"
          on:click={() => denyPairingAction(pairingStatus?.requestId || '')}
          disabled={pairingActionLoading}
        >
          Deny
        </button>
      </div>
    </div>
  {/if}

  <!-- Header Card -->
  <div class="devices-header-card">
    <div class="header-text-group">
      <h3>Cryptographically Trusted Devices</h3>
      <p>Devices authenticated with Ed25519 public keys. Trusted devices can be granted automatic approval to bypass the manual transfer prompt.</p>
    </div>
    <div class="header-actions">
      {#if pairingStatus && !pairingStatus.active}
        <button
          type="button"
          class="button secondary small"
          on:click={reArmPairingAction}
          disabled={rearmingLoading}
          title="Re-open 30-second window to accept new pairing requests"
        >
          {rearmingLoading ? 'Arming…' : 'Pair New Device'}
        </button>
      {/if}
      <button
        type="button"
        class="button ghost small"
        on:click={loadTrustedDevices}
        disabled={loadingDevices}
      >
        ↻ Refresh
      </button>
    </div>
  </div>

  <!-- DEVICES LIST OR INFORMATIVE EMPTY STATE -->
  {#if loadingDevices}
    <div class="loading-state">Loading trusted devices…</div>
  {:else if trustedDevices.length > 0}
    <div class="devices-grid">
      {#each trustedDevices as dev (dev.id)}
        <div class="device-row">
          <div class="device-row-head">
            <div class="device-avatar-icon">P</div>
            <div class="device-identity">
              <strong class="device-name">{dev.name || 'Unnamed Device'}</strong>
              <span class="device-fingerprint tabular">{formatKeyFingerprint(dev.publicKey)}</span>
            </div>
            <button
              type="button"
              class="button ghost small"
              on:click={async () => {
                try {
                  const res = await PingConnectedDevices(dev.id)
                  showToast(res.message, res.rateLimited ? 'warning' : res.delivered ? 'success' : 'info')
                } catch (err: any) {
                  showToast(err?.message || String(err), 'error')
                }
              }}
              title="Send Find My Device ping alert"
            >
               Ping
            </button>
            <button
              type="button"
              class="button danger small ghost-danger"
              on:click={() => requestRevoke(dev)}
              title="Revoke trust"
            >
              Revoke
            </button>
          </div>

          <div class="device-meta-row">
            <div class="meta-item">
              <span class="meta-lbl">Paired:</span>
              <span class="meta-val tabular">{fmtTime(dev.pairedAt)}</span>
            </div>
            <div class="meta-item">
              <span class="meta-lbl">Last Seen:</span>
              <span class="meta-val tabular">{dev.lastSeen ? fmtTime(dev.lastSeen) : 'Active now'}</span>
            </div>
          </div>

          <div class="auto-approve-toggle-box">
            <label class="toggle-label">
              <input
                type="checkbox"
                checked={dev.autoApprove}
                on:change={(e) => setDeviceAutoApproveAction(dev.id, e.currentTarget.checked)}
              />
              <span class="toggle-text">
                <strong>Automatic Approval</strong>
                <small>Allow safe files within limits from this trusted device without a manual prompt</small>
              </span>
            </label>

            {#if dev.autoApprove}
              <div class="device-policy-rules">
                <label class="policy-field">
                  <span>Max auto-approve batch size</span>
                  <select
                    class="text-input compact"
                    value={String(effectiveMaxBytes(dev))}
                    on:change={(e) => updatePolicy(dev, { maxAutoApproveBytes: Number(e.currentTarget.value) })}
                  >
                    <option value={String(10 * 1024 * 1024)}>10 MiB</option>
                    <option value={String(50 * 1024 * 1024)}>50 MiB</option>
                    <option value={String(100 * 1024 * 1024)}>100 MiB (Default)</option>
                    <option value={String(500 * 1024 * 1024)}>500 MiB</option>
                    <option value="-1">Unlimited</option>
                  </select>
                </label>

                <label class="policy-check">
                  <input
                    type="checkbox"
                    checked={!!dev.allowExecutables}
                    on:change={(e) => updatePolicy(dev, { allowExecutables: e.currentTarget.checked })}
                  />
                  <span>Allow auto-approving executables (e.g. .exe, .dmg, .apk)</span>
                </label>

                <label class="policy-check">
                  <input
                    type="checkbox"
                    checked={!!dev.allowScripts}
                    on:change={(e) => updatePolicy(dev, { allowScripts: e.currentTarget.checked })}
                  />
                  <span>Allow auto-approving scripts (e.g. .sh, .ps1, .bat)</span>
                </label>
              </div>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {:else}
    <!-- RICH INFORMATIVE EMPTY STATE -->
    <div class="devices-empty-guide">
      <h3>No Trusted Devices Paired Yet</h3>
      <p class="empty-intro">
        Pairing creates a cryptographic trust relationship between your desktop and mobile phone so you don’t have to scan QR codes or approve transfers every single time.
      </p>

      <div class="guide-cards-grid">
        <div class="guide-card">
          <strong>Ed25519 Signatures</strong>
          <p>Every paired phone generates a private key stored strictly in hardware/browser keystore. Zero passwords or cloud accounts.</p>
        </div>

        <div class="guide-card">
          <strong>Automatic Approval</strong>
          <p>When enabled, files sent from your paired phone bypass the manual confirmation prompt and stream directly to your receive folder.</p>
        </div>

        <div class="guide-card">
          <strong>Revoke Any Time</strong>
          <p>You maintain complete control. Revoking a device instantly drops its cryptographic capability on the local network.</p>
        </div>
      </div>

      <div class="how-to-pair-box">
        <strong>How to Pair:</strong>
        <span>Start a session in <strong>Personal Transfer</strong> and tap “Pair Device” on your phone’s browser when scanning the QR code.</span>
      </div>
    </div>
  {/if}

  <!-- Watch Folders & Incremental Folder Sync Panel (G30) -->
  <div class="devices-header-card" style="flex-direction: column; align-items: stretch; gap: var(--space-sm); margin-top: var(--space-xs);">
    <div style="display: flex; justify-content: space-between; align-items: center; gap: var(--space-sm); flex-wrap: wrap;">
      <div class="header-text-group">
        <h3>Watch Folders (Incremental Folder Sync)</h3>
        <p>Explicitly selected folders stay incrementally synchronized with mutually paired, Auto-Approve trusted desktop peers over TLS 1.3. Non-destructive append/update is default; deletions never propagate unless explicitly authorized.</p>
      </div>
      <button type="button" class="button ghost small" on:click={refreshWatchFolders}>↻ Refresh Sync</button>
    </div>

    <div class="wf-grid">
      <div>
        <label for="wf-path" class="meta-lbl" style="display:block; margin-bottom: var(--space-2xs);">Approved Local Folder</label>
        <div style="display:flex; gap: var(--space-2xs);">
          <input id="wf-path" type="text" class="text-input" placeholder="/path/to/folder" bind:value={wfPath} style="flex:1; min-width:0;" />
          <button type="button" class="button secondary small" on:click={pickWatchFolder}>Browse…</button>
        </div>
      </div>
      <div>
        <label for="wf-name" class="meta-lbl" style="display:block; margin-bottom: var(--space-2xs);">Sync Label</label>
        <input id="wf-name" type="text" class="text-input" placeholder="ProjectDocs" bind:value={wfName} />
      </div>
      <div>
        <label for="wf-peer" class="meta-lbl" style="display:block; margin-bottom: var(--space-2xs);">Trusted Auto-Approve Peer</label>
        <select id="wf-peer" class="text-input" bind:value={wfPeerDeviceId}>
          <option value="">Select paired peer…</option>
          {#each trustedDevices.filter((d) => d.autoApprove) as td (td.id)}
            <option value={td.id}>{td.name} ({td.id.slice(0, 8)}…)</option>
          {/each}
        </select>
      </div>
      <div>
        <label for="wf-addr" class="meta-lbl" style="display:block; margin-bottom: var(--space-2xs);">Peer Address (Optional host:port)</label>
        <input id="wf-addr" type="text" class="text-input" placeholder="192.168.1.50:43821" bind:value={wfPeerAddress} />
      </div>
      <div>
        <label for="wf-dir" class="meta-lbl" style="display:block; margin-bottom: var(--space-2xs);">Sync Direction</label>
        <select id="wf-dir" class="text-input" bind:value={wfDirection}>
          <option value="one_way_send">One-Way Send (Recommended)</option>
          <option value="one_way_receive">One-Way Receive</option>
          <option value="two_way">Two-Way Sync</option>
        </select>
      </div>
      <div style="display:flex; flex-direction:column; justify-content:flex-end; gap: var(--space-2xs);">
        {#if wfDirection === 'two_way'}
          <label style="display:flex; align-items:center; gap: var(--space-2xs); font-size:12px;">
            <input type="checkbox" bind:checked={wfTwoWayDelete} />
            <span>Authorize two-way deletion propagation</span>
          </label>
        {/if}
        <button type="button" class="button primary small" disabled={wfBusy} on:click={addWatchFolderAction}>
          {wfBusy ? 'Adding…' : '+ Add Watch Folder'}
        </button>
      </div>
    </div>

    {#if wfError}
      <div class="meta-val" style="color: var(--danger); font-size: 12.5px;">{wfError}</div>
    {/if}

    {#if watchFolders.length === 0}
      <div class="meta-lbl">No watch folders configured yet.</div>
    {:else}
      <div class="devices-grid">
        {#each watchFolders as wf (wf.id)}
          <div class="device-row">
            <div class="device-row-head">
              <div class="device-avatar-icon">F</div>
              <div class="device-identity">
                <span class="device-name">{wf.name}</span>
                <span class="device-fingerprint">{wf.direction}, state: {wf.state}</span>
              </div>
              <button type="button" class="button ghost-danger small" on:click={() => removeWatch(wf)}>Remove</button>
            </div>
            <div class="device-meta-row" style="flex-direction: column; gap: var(--space-2xs);">
              <div><span class="meta-lbl">Root:</span> <code style="font-size:11px; word-break:break-all;">{wf.localPath}</code></div>
              <div><span class="meta-lbl">Peer:</span> <span class="meta-val">{wf.peerDeviceId.slice(0, 12)}…</span> {#if wf.peerAddress}· {wf.peerAddress}{/if}</div>
              <div><span class="meta-lbl">Synced files:</span> <span class="meta-val">{wf.filesSynced}</span> {#if wf.twoWayDeleteAuthorized}· <strong>2-way delete enabled</strong>{/if}</div>
              {#if wf.lastError}
                <div style="color: var(--danger); font-size: 11.5px;">Error: {wf.lastError}</div>
              {/if}
            </div>
            <div style="display:flex; flex-wrap:wrap; gap: var(--space-xs);">
              <button type="button" class="button primary small" disabled={!wf.enabled || wf.paused} on:click={() => syncWatchNow(wf)}>Sync Now</button>
              <button type="button" class="button secondary small" disabled={!wf.enabled} on:click={() => toggleWatchPause(wf)}>{wf.paused ? 'Resume' : 'Pause'}</button>
              <button type="button" class="button ghost small" on:click={() => toggleWatchEnabled(wf)}>{wf.enabled ? 'Disable' : 'Enable'}</button>
              {#if wf.direction === 'two_way'}
                <button type="button" class="button ghost small" on:click={async () => {
                  await SetWatchFolderTwoWayDelete(wf.id, !wf.twoWayDeleteAuthorized)
                  await refreshWatchFolders()
                }}>
                  {wf.twoWayDeleteAuthorized ? 'Lock Deletions' : 'Allow 2-Way Delete'}
                </button>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>
</div>

<!-- Confirm Revoke Modal -->
<ConfirmModal
  isOpen={confirmRevokeOpen}
  title="Revoke Trusted Device?"
  message={`Are you sure you want to revoke trust for "${deviceToRevoke?.name}"? Future file transfers from this device will require manual pairing again.`}
  confirmText="Revoke Device"
  danger={true}
  onConfirm={confirmRevoke}
  onCancel={() => { confirmRevokeOpen = false }}
/>

<style>
  .devices-view-container {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    width: 100%;
  }

  .pairing-alert-banner {
    background: var(--warning-subtle);
    border: 1.5px solid var(--warning-border);
    border-radius: 0;
    padding: var(--space-sm) var(--space-md);
    display: flex;
    align-items: center;
    gap: var(--space-md);
  }

  .alert-icon-box {
    font-size: 24px;
  }

  .alert-text-col {
    flex: 1;
    min-width: 0;
  }

  .alert-text-col strong {
    font-size: 14px;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .alert-text-col p {
    margin: 0;
    font-size: 12.5px;
    color: var(--text-secondary);
  }

  .alert-actions-row {
    display: flex;
    gap: var(--space-xs);
  }

  .devices-header-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    justify-content: space-between;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-sm);
  }

  .header-text-group {
    flex: 1 1 16rem;
    min-width: 0;
  }

  .header-text-group h3 {
    margin: 0 0 var(--space-2xs);
    font-size: 18px;
    font-weight: 500;
  }

  .header-text-group p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
    max-width: 600px;
  }

  .header-actions {
    display: flex;
    gap: var(--space-xs);
    flex-wrap: wrap;
  }

  /* DEVICES GRID */
  .devices-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
    gap: var(--space-md);
  }

  .device-row {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .device-row-head {
    display: flex;
    align-items: center;
    gap: var(--space-sm);
  }

  .device-avatar-icon {
    width: 36px;
    height: 36px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 16px;
  }

  .device-identity {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .device-name {
    font-size: 14px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .device-fingerprint {
    font-family: var(--font-ui);
    font-size: 11px;
    color: var(--text-muted);
  }

  .ghost-danger {
    background: transparent;
    color: var(--danger);
    border: 1px solid var(--danger-border);
  }

  .ghost-danger:hover {
    background: var(--danger-subtle);
  }

  .device-meta-row {
    display: flex;
    justify-content: space-between;
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border-radius: 0;
    font-size: 11.5px;
  }

  .meta-lbl {
    color: var(--text-muted);
    font-size: 12.5px;
    line-height: 1.5;
    margin-right: var(--space-2xs);
  }

  /* Watch-folder field grid: wide enough columns that every label fits on one
     line, so the controls in a row share a baseline. */
  .wf-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: var(--space-xs);
    padding: var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
  }

  @media (max-width: 1180px) {
    .wf-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  @media (max-width: 820px) {
    .wf-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .wf-grid > div {
    min-width: 0;
  }

  .meta-val {
    color: var(--text-primary);
    font-weight: 500;
  }

  .auto-approve-toggle-box {
    border-top: 1px solid var(--border-subtle);
    padding-top: var(--space-sm);
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .device-policy-rules {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    padding: var(--space-xs) var(--space-sm);
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .policy-field {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-xs);
    font-size: 12px;
    color: var(--text-secondary);
  }

  .policy-check {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    font-size: 11.5px;
    color: var(--text-secondary);
    cursor: pointer;
  }

  .toggle-label {
    display: flex;
    align-items: flex-start;
    gap: var(--space-xs);
    cursor: pointer;
  }

  .toggle-label input {
    width: 16px;
    height: 16px;
    margin-top: var(--space-3xs);
    accent-color: var(--accent);
    cursor: pointer;
  }

  .toggle-text strong {
    display: block;
    font-size: 12.5px;
    color: var(--text-primary);
  }

  .toggle-text small {
    display: block;
    font-size: 11px;
    color: var(--text-muted);
    line-height: 1.35;
  }

  /* INFORMATIVE EMPTY GUIDE */
  .devices-empty-guide {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-xl) var(--space-lg);
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: var(--space-sm);
  }

  .devices-empty-guide h3 {
    margin: 0;
    font-size: 18px;
    font-weight: 500;
  }

  .empty-intro {
    margin: 0;
    font-size: 13.5px;
    color: var(--text-secondary);
    max-width: 580px;
    line-height: 1.5;
  }

  .guide-cards-grid {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: var(--space-md);
    width: 100%;
    max-width: 780px;
    margin-top: var(--space-sm);
    text-align: left;
  }

  @media (max-width: 750px) {
    .guide-cards-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .guide-card {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    padding: var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
  }

  .guide-card strong {
    font-size: 13px;
    color: var(--text-primary);
  }

  .guide-card p {
    margin: 0;
    font-size: 11.5px;
    color: var(--text-secondary);
    line-height: 1.4;
  }

  .how-to-pair-box {
    margin-top: var(--space-sm);
    padding: var(--space-xs) var(--space-md);
    border-radius: 0;
    background: var(--accent-subtle);
    font-size: 12.5px;
    color: var(--accent);
  }

  .loading-state {
    padding: var(--space-xl);
    text-align: center;
    color: var(--text-muted);
  }
</style>
