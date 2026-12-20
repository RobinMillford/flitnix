<script lang="ts">
  import { main } from '../../wailsjs/go/models'
  import type { netenv, version, power, transfer, client, clipboard, remote, shellint } from '../../wailsjs/go/models'
  import {
    ApplyHistoryRetentionNow, QueryTransferHistory,
    GetLocalHTTPSStatus, ExportLocalCACert, RemoveLocalCACert,
    ListKnownHosts, RemoveKnownHost,
    GetClipboardSyncStatus, SetClipboardSyncPaused,
    SelectDownloadDirectory, SwitchDestinationProfile,
    GetRemoteStatus,
    GetFileManagerIntegrationStatus, InstallFileManagerIntegration, RemoveFileManagerIntegration
  } from '../../wailsjs/go/main/App.js'
  import { openExternalURL, formatBytes } from '../utils'
  import logoUrl from '../assets/images/logo-universal.png'

  export let settingsState: main.SettingsView
  export let interfaces: netenv.View[] = []
  export let networkState: netenv.NetworkState | null = null
  export let refreshingNetwork: boolean = false
  export let onRefreshNetwork: () => void = () => {}
  export let appVersionInfo: version.Info | null = null
  export let updateAvailableBadge: boolean = false
  export let savingSettings: boolean = false
  export let settingsSavedAlert: string = ''
  export let settingsError: string = ''
  export let sleepInhibition: power.Status | null = null
  export let storageStatus: transfer.StorageStatus | null = null
  export let onRefreshStorage: () => void = () => {}

  export let handleSelectDownloadDir: () => void = () => {}
  export let handleOpenDownloadFolder: () => void = () => {}
  export let handleSaveSettings: () => void = () => {}
  export let handleResetSettings: () => void = () => {}
  export let applyTheme: (theme: string) => void = () => {}
  export let openUpdateModal: () => void = () => {}
  export let requestedSection: 'general' | 'storage' | 'network' | 'appearance' | 'about' | null = null

  let activeSection: 'general' | 'storage' | 'network' | 'appearance' | 'about' = 'general'
  $: if (requestedSection) {
    activeSection = requestedSection
  }
  let remoteStatus: remote.StatusSnapshot | null = null
  let stunInputText: string = ''
  let turnInputText: string = ''
  $: if (settingsState) {
    const sTxt = (settingsState.stunUrls || []).join(', ')
    if (sTxt !== stunInputText && document.activeElement?.id !== 'remote-stun-input') {
      stunInputText = sTxt
    }
    const tTxt = (settingsState.turnUrls || []).join(', ')
    if (tTxt !== turnInputText && document.activeElement?.id !== 'remote-turn-input') {
      turnInputText = tTxt
    }
  }
  async function refreshRemoteStatus(): Promise<void> {
    try {
      remoteStatus = await GetRemoteStatus()
    } catch {
      // ignore
    }
  }
  $: if (activeSection === 'network') {
    refreshRemoteStatus()
  }
  let historyStoreSizeBytes: number = 0
  let historyTotalRecords: number = 0
  let pruningHistory: boolean = false
  let pruneMessage: string = ''
  let localHttpsStatus: main.LocalHTTPSStatus | null = null
  let knownHosts: client.KnownHostEntry[] = []
  let httpsActionMessage: string = ''
  let httpsActionError: string = ''
  let workingHttpsAction: boolean = false
  let clipboardStatus: clipboard.StatusView | null = null
  let newProfileName: string = ''
  let newProfilePath: string = ''
  let newProfileOrg: string = 'flat'
  let profileActionMsg: string = ''

  async function pickNewProfileFolder(): Promise<void> {
    try {
      const dir = await SelectDownloadDirectory()
      if (dir) newProfilePath = dir
    } catch (err: any) {
      settingsError = err?.message || String(err)
    }
  }

  async function addDestinationProfile(): Promise<void> {
    const name = newProfileName.trim()
    if (!name) {
      profileActionMsg = 'Enter a profile name first.'
      return
    }
    const id = 'prof-' + Date.now().toString(36)
    const profiles = [...(settingsState.destinationProfiles ?? [])]
    profiles.push({
      id,
      name,
      path: newProfilePath.trim(),
      organizationRule: newProfileOrg
    })
    settingsState = main.SettingsView.createFrom({ ...settingsState, destinationProfiles: profiles })
    newProfileName = ''
    newProfilePath = ''
    newProfileOrg = 'flat'
    profileActionMsg = 'Profile added. Save Settings or Quick Switch below.'
  }

  async function quickSwitchProfile(profileId: string): Promise<void> {
    profileActionMsg = ''
    settingsError = ''
    try {
      // Ensure profiles list is saved first so backend recognizes newly added profiles
      await handleSaveSettings()
      const updated = await SwitchDestinationProfile(profileId)
      if (updated) {
        settingsState = updated
      }
      profileActionMsg = 'Switched active destination profile.'
      onRefreshStorage()
    } catch (err: any) {
      settingsError = err?.message || String(err)
    }
  }

  function removeDestinationProfile(profileId: string): void {
    const profiles = (settingsState.destinationProfiles ?? []).filter((p) => p.id !== profileId)
    settingsState = main.SettingsView.createFrom({
      ...settingsState,
      destinationProfiles: profiles,
      activeDestinationProfileId: settingsState.activeDestinationProfileId === profileId ? '' : settingsState.activeDestinationProfileId
    })
  }

  async function refreshClipboardStatus(): Promise<void> {
    try {
      clipboardStatus = (await GetClipboardSyncStatus()) ?? null
    } catch {
      // ignore in non-Wails preview environments
    }
  }

  async function handleToggleClipboardPause(): Promise<void> {
    if (!clipboardStatus) return
    try {
      clipboardStatus = await SetClipboardSyncPaused(!clipboardStatus.paused)
    } catch {
      // ignore
    }
  }

  async function refreshNetworkSecurityInfo(): Promise<void> {
    try {
      const [httpsSt, khList] = await Promise.all([
        GetLocalHTTPSStatus(),
        ListKnownHosts()
      ])
      localHttpsStatus = httpsSt ?? null
      knownHosts = khList ?? []
    } catch {
      // ignore in non-Wails preview environments
    }
  }

  async function handleExportLocalCA(): Promise<void> {
    workingHttpsAction = true
    httpsActionMessage = ''
    httpsActionError = ''
    try {
      const savedPath = await ExportLocalCACert()
      await refreshNetworkSecurityInfo()
      if (savedPath) {
        httpsActionMessage = `Exported Local Root CA certificate to ${savedPath}. Install it in your phone or desktop trust store to use Local HTTPS without browser warnings.`
      }
    } catch (err: any) {
      httpsActionError = err?.message || String(err)
    } finally {
      workingHttpsAction = false
    }
  }

  async function handleRemoveLocalCA(): Promise<void> {
    workingHttpsAction = true
    httpsActionMessage = ''
    httpsActionError = ''
    try {
      await RemoveLocalCACert()
      settingsState.localHttpsEnabled = false
      await refreshNetworkSecurityInfo()
      httpsActionMessage = 'Removed Local Root CA and disabled Local HTTPS. Plain Local HTTP and Desktop TLS 1.3 remain available.'
    } catch (err: any) {
      httpsActionError = err?.message || String(err)
    } finally {
      workingHttpsAction = false
    }
  }

  async function handleRemoveKnownHost(hostId: string): Promise<void> {
    httpsActionMessage = ''
    httpsActionError = ''
    try {
      await RemoveKnownHost(hostId)
      await refreshNetworkSecurityInfo()
      httpsActionMessage = `Removed pinned identity for ${hostId.slice(0, 12)}…. The next connection will require fresh verification.`
    } catch (err: any) {
      httpsActionError = err?.message || String(err)
    }
  }

  async function refreshHistoryStorageInfo(): Promise<void> {
    try {
      const res = await QueryTransferHistory({ limit: 1, offset: 0 } as main.HistoryFilterView)
      historyTotalRecords = res?.stats?.totalRecords ?? 0
      historyStoreSizeBytes = res?.storeSizeBytes ?? 0
    } catch {
      // ignore in environments without Wails runtime
    }
  }

  async function handlePruneHistoryNow(): Promise<void> {
    pruningHistory = true
    pruneMessage = ''
    try {
      await handleSaveSettings()
      const removed = await ApplyHistoryRetentionNow()
      await refreshHistoryStorageInfo()
      pruneMessage = removed > 0 ? `Pruned ${removed} expired metadata entries (files on disk kept).` : 'History index is already within retention limits.'
    } catch (err: any) {
      pruneMessage = err?.message || String(err)
    } finally {
      pruningHistory = false
    }
  }

  let shellIntStatus: shellint.Status | null = null
  let shellIntBusy = false
  let shellIntMessage = ''
  let shellIntError = ''

  async function refreshFileManagerStatus(): Promise<void> {
    try {
      shellIntStatus = await GetFileManagerIntegrationStatus()
    } catch {
      // ignore in environments without Wails runtime
    }
  }

  async function handleInstallFileManagerIntegration(): Promise<void> {
    shellIntBusy = true
    shellIntMessage = ''
    shellIntError = ''
    try {
      shellIntStatus = await InstallFileManagerIntegration()
      shellIntMessage = 'File manager "Open With" and "Share with Flitnix" menus enabled.'
    } catch (err: any) {
      shellIntError = err?.message || String(err)
    } finally {
      shellIntBusy = false
    }
  }

  async function handleRemoveFileManagerIntegration(): Promise<void> {
    shellIntBusy = true
    shellIntMessage = ''
    shellIntError = ''
    try {
      shellIntStatus = await RemoveFileManagerIntegration()
      shellIntMessage = 'Removed user-scoped file manager menu entries.'
    } catch (err: any) {
      shellIntError = err?.message || String(err)
    } finally {
      shellIntBusy = false
    }
  }

  $: if (activeSection === 'general') {
    void refreshClipboardStatus()
    void refreshFileManagerStatus()
  }
  $: if (activeSection === 'storage') {
    void refreshHistoryStorageInfo()
  }
  $: if (activeSection === 'network') {
    void refreshNetworkSecurityInfo()
  }

  $: uniqueInterfaces = interfaces.filter((item, index, self) =>
    index === self.findIndex((t) => t.name === item.name)
  )
</script>

<div class="settings-view-container">
  <!-- Alerts -->
  {#if settingsSavedAlert}
    <div class="settings-alert success">
      <span></span>
      <span>{settingsSavedAlert}</span>
    </div>
  {/if}
  {#if settingsError}
    <div class="settings-alert error">
      <span>!</span>
      <span>{settingsError}</span>
    </div>
  {/if}

  <!-- Segmented Section Navigation -->
  <div class="settings-nav-bar">
    <button
      type="button"
      class="settings-nav-tab"
      class:active={activeSection === 'general'}
      on:click={() => { activeSection = 'general' }}
    >
      S General
    </button>
    <button
      type="button"
      class="settings-nav-tab"
      class:active={activeSection === 'storage'}
      on:click={() => { activeSection = 'storage' }}
    >
      F Storage & Transfers
    </button>
    <button
      type="button"
      class="settings-nav-tab"
      class:active={activeSection === 'network'}
      on:click={() => { activeSection = 'network' }}
    >
      N Network
    </button>
    <button
      type="button"
      class="settings-nav-tab"
      class:active={activeSection === 'appearance'}
      on:click={() => { activeSection = 'appearance' }}
    >
      A Appearance
    </button>
    <button
      type="button"
      class="settings-nav-tab"
      class:active={activeSection === 'about'}
      on:click={() => { activeSection = 'about' }}
    >
      About & Updates
      {#if updateAvailableBadge}
        <span class="tab-update-dot"></span>
      {/if}
    </button>
  </div>

  <!-- SECTION 1: GENERAL -->
  {#if activeSection === 'general'}
    <div class="settings-card-body">
      <div class="card-section-head">
        <h4>Session Automation</h4>
        <p>Configure how Flitnix behaves when opened on your computer.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.autoStartSession}
          />
          <div class="toggle-text-block">
            <strong>Automatically start pairing session on launch</strong>
            <span>Prepares the local server immediately when Flitnix opens so your phone can scan and connect right away.</span>
          </div>
        </label>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Opt-In Automatic Clipboard Sync (Trusted Devices Only)</h4>
        <p>Disabled by default. When explicitly enabled, plain UTF-8 clipboard text (up to 64 KiB) syncs ephemerally between active trusted devices without saving to disk history.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.autoClipboardSync}
          />
          <div class="toggle-text-block">
            <strong>Enable automatic clipboard synchronization with trusted devices</strong>
            <span>Never enabled in Guest Drop Box rooms or for untrusted QR sessions. Concealed password-manager items are skipped where OS metadata identifies them. Save Settings to apply.</span>
          </div>
        </label>
        {#if clipboardStatus}
          <div class="storage-card" style="margin-top: var(--space-xs); display:flex; align-items:center; justify-content:space-between; gap: var(--space-sm);">
            <div>
              <span class="status-tag {clipboardStatus.enabled && !clipboardStatus.paused ? 'ready' : 'neutral'}">
                {#if !clipboardStatus.enabled}
                  Disabled (Default)
                {:else if clipboardStatus.paused}
                  Paused
                {:else if clipboardStatus.watching}
                  Watching ({clipboardStatus.backendName})
                {:else}
                  Standby (Waiting for Trusted Peer)
                {/if}
              </span>
              {#if clipboardStatus.unsupportedReason}
                <p class="setting-hint" style="margin-top: var(--space-2xs);">{clipboardStatus.unsupportedReason}</p>
              {:else if clipboardStatus.lastSkippedReason}
                <p class="setting-hint" style="margin-top: var(--space-2xs);">Last skip: {clipboardStatus.lastSkippedReason}</p>
              {/if}
            </div>
            {#if clipboardStatus.enabled}
              <button type="button" class="button secondary small" on:click={handleToggleClipboardPause}>
                {clipboardStatus.paused ? 'Resume Sync' : 'Pause Sync'}
              </button>
            {/if}
          </div>
        {/if}
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Always-Ready Tray & Autostart</h4>
        <p>Keep Flitnix available in the background so your devices can connect without opening the window first.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.minimizeToTray}
            disabled={settingsState.traySupported === false}
          />
          <div class="toggle-text-block">
            <strong>Minimize to system tray / menu bar on close</strong>
            <span>Hides the window while keeping LAN discovery and incoming transfer approvals running.</span>
          </div>
        </label>
        {#if settingsState.traySupported === false}
          <span class="setting-hint">System tray indicator is unavailable in this desktop session; closing will quit Flitnix.</span>
        {/if}
      </div>

      <div class="setting-row" style="margin-top: var(--space-sm);">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.launchOnLogin}
            disabled={settingsState.autostartSupported === false}
          />
          <div class="toggle-text-block">
            <strong>Launch Flitnix silently when logging in</strong>
            <span>Starts Flitnix minimized to the tray on desktop login (no background telemetry or cloud login).</span>
          </div>
        </label>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Share from File Manager (Open With)</h4>
        <p>Pick any file or folder in Explorer (Open With, right-click, &amp; Send To), Finder (Open With &amp; Quick Action), GNOME Files, KDE Dolphin (Plasma 5 &amp; 6), Cinnamon Nemo, XFCE Thunar (Send To), or MATE Caja to share without opening the app first.</p>
      </div>

      <div class="setting-row">
        {#if shellIntStatus && shellIntStatus.supported === false}
          <span class="setting-hint">{shellIntStatus.details || 'File-manager integration is not available on this platform.'}</span>
        {:else}
          <div class="storage-card" style="display: flex; flex-direction: column; gap: var(--space-xs);">
            <div style="display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-xs);">
              <span class="status-tag {shellIntStatus?.openWithInstalled ? 'ready' : 'neutral'}">
                Open With: {shellIntStatus?.openWithInstalled ? 'Enabled' : 'Not registered'}
              </span>
              <span class="status-tag {shellIntStatus?.contextMenuInstalled ? 'ready' : 'neutral'}">
                Share Menu: {shellIntStatus?.contextMenuInstalled ? 'Enabled' : 'Not registered'}
              </span>
            </div>
            {#if shellIntStatus?.details}
              <p class="setting-hint" style="margin: 0;">{shellIntStatus.details}</p>
            {/if}
            <div style="display: flex; flex-wrap: wrap; gap: var(--space-xs);">
              <button
                type="button"
                class="button primary small"
                disabled={shellIntBusy}
                on:click={handleInstallFileManagerIntegration}
              >
                {shellIntBusy ? 'Working…' : (shellIntStatus?.openWithInstalled && shellIntStatus?.contextMenuInstalled ? 'Refresh Integration' : 'Enable Open With & Share Menu')}
              </button>
              {#if shellIntStatus?.openWithInstalled || shellIntStatus?.contextMenuInstalled}
                <button
                  type="button"
                  class="button secondary small"
                  disabled={shellIntBusy}
                  on:click={handleRemoveFileManagerIntegration}
                >
                  Remove
                </button>
              {/if}
            </div>
            {#if shellIntMessage}
              <p class="setting-hint" style="color: var(--success); margin: 0;">{shellIntMessage}</p>
            {/if}
            {#if shellIntError}
              <p class="setting-hint" style="color: var(--danger); margin: 0;">{shellIntError}</p>
            {/if}
          </div>
        {/if}
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Desktop Notifications</h4>
        <p>Control native OS alerts and interactive transfer approval prompts.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.notificationsEnabled}
          />
          <div class="toggle-text-block">
            <strong>Enable native OS notifications</strong>
            <span>Notify when transfers arrive, finish, or need your decision while Flitnix is in the background.</span>
          </div>
        </label>
      </div>

      <div class="setting-row" style="margin-top: var(--space-sm);">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.quietMode}
            disabled={!settingsState.notificationsEnabled}
          />
          <div class="toggle-text-block">
            <strong>Pause notifications (Do Not Disturb)</strong>
            <span>Temporarily silence all desktop popups while still recording transfers in History.</span>
          </div>
        </label>
      </div>

      <div class="setting-row" style="margin-top: var(--space-sm);">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.hideNotificationFilenames}
            disabled={!settingsState.notificationsEnabled}
          />
          <div class="toggle-text-block">
            <strong>Hide file and sender names in notifications</strong>
            <span>Masks sensitive filenames, Quick Text snippets, and device names in OS banners.</span>
          </div>
        </label>
      </div>

      {#if settingsState.notificationsEnabled}
        <div class="setting-row" style="margin-top: var(--space-sm); padding-left: var(--space-md); display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: var(--space-xs);">
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyIncomingTransfers} />
            <span class="toggle-text-block"><strong>Incoming transfer requests</strong></span>
          </label>
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyCompletedTransfers} />
            <span class="toggle-text-block"><strong>Completed transfers</strong></span>
          </label>
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyFailedTransfers} />
            <span class="toggle-text-block"><strong>Transfer failures</strong></span>
          </label>
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyPairingRequests} />
            <span class="toggle-text-block"><strong>Device pairing alerts</strong></span>
          </label>
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyGuestRequests} />
            <span class="toggle-text-block"><strong>Guest Drop Box alerts</strong></span>
          </label>
          <label class="toggle-control-label">
            <input type="checkbox" bind:checked={settingsState.notifyQuickText} />
            <span class="toggle-text-block"><strong>Quick Text while hidden</strong></span>
          </label>
        </div>
      {/if}

      {#if sleepInhibition}
        <div class="card-section-head" style="margin-top: var(--space-md);">
          <h4>System Power & Sleep</h4>
          <p>Desktop sleep prevention during active network transfers.</p>
        </div>
        <div class="setting-row">
          <div class="info-block">
            <span class="info-label">Current Sleep Inhibition:</span>
            <span class="status-tag {sleepInhibition.active ? 'ready' : 'neutral'}">
              {sleepInhibition.active ? 'Active (Sleep Inhibited)' : 'Idle (Normal Sleep Allowed)'}
            </span>
          </div>
        </div>
      {/if}
    </div>

  <!-- SECTION 2: STORAGE & TRANSFERS -->
  {:else if activeSection === 'storage'}
    <div class="settings-card-body">
      <div class="card-section-head">
        <h4>Receive Directory</h4>
        <p>Incoming files and folders from paired devices and drop box guests are saved here.</p>
      </div>

      <div class="setting-row">
        <div class="path-control-box">
          <input
            type="text"
            class="text-input"
            readonly
            value={settingsState.downloadDir || settingsState.effectiveDir || 'Default (Downloads/Flitnix)'}
          />
          <div class="path-btn-group">
            <button type="button" class="button secondary small" on:click={handleSelectDownloadDir}>
              Browse…
            </button>
            <button type="button" class="button ghost small" on:click={handleOpenDownloadFolder}>
              Open Folder
            </button>
            {#if settingsState.downloadDir}
              <button
                type="button"
                class="button ghost small"
                on:click={() => { settingsState.downloadDir = ''; }}
              >
                Reset Default
              </button>
            {/if}
          </div>
        </div>
        <span class="setting-hint">Effective path: <code>{settingsState.effectiveDir || settingsState.downloadDir}</code></span>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Automatic Media Organization</h4>
        <p>Optionally route incoming files directly into organized subfolders inside your receive directory without post-transfer copying.</p>
      </div>
      <div class="setting-row">
        <label for="org-rule-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Subfolder organization rule</label>
        <select id="org-rule-select" class="text-input" bind:value={settingsState.organizationRule}>
          <option value="flat">Flat, save directly in the receive directory (Default)</option>
          <option value="by_device">By Device, group inside a sanitized folder per device</option>
          <option value="by_type">By Type, Images, Videos, Audio, Documents, Archives, Other</option>
          <option value="by_date">By Date, group by month (YYYY-MM)</option>
        </select>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Destination Profiles</h4>
        <p>Save multiple destination folders with organization presets and switch with one click.</p>
      </div>
      <div class="setting-row">
        {#if (settingsState.destinationProfiles ?? []).length > 0}
          <div style="display:flex; flex-direction:column; gap: var(--space-xs); margin-bottom: var(--space-sm);">
            {#each settingsState.destinationProfiles ?? [] as prof (prof.id)}
              <div class="storage-card" style="display:flex; align-items:center; justify-content:space-between; gap: var(--space-xs); padding: var(--space-xs) var(--space-sm);">
                <div style="min-width:0;">
                  <strong>{prof.name}</strong>
                  {#if settingsState.activeDestinationProfileId === prof.id}
                    <span class="status-tag ready" style="margin-left: var(--space-2xs);">Active</span>
                  {/if}
                  <div class="setting-hint" style="margin-top: var(--space-3xs); word-break:break-all;">
                    {prof.path || 'Default (Downloads/Flitnix)'}, Rule: <code>{prof.organizationRule}</code>
                  </div>
                </div>
                <div class="path-btn-group">
                  <button type="button" class="button secondary small" on:click={() => quickSwitchProfile(prof.id)}>
                    Switch
                  </button>
                  <button type="button" class="button ghost small" on:click={() => removeDestinationProfile(prof.id)}>
                    Remove
                  </button>
                </div>
              </div>
            {/each}
          </div>
        {/if}

        <div style="display:grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: var(--space-xs); align-items:end;">
          <div>
            <label for="new-prof-name" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">Profile name</label>
            <input id="new-prof-name" type="text" class="text-input" placeholder="e.g. Work Photos" bind:value={newProfileName} maxlength="64" />
          </div>
          <div>
            <label for="new-prof-path" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">Folder (optional)</label>
            <div style="display:flex; gap: var(--space-2xs);">
              <input id="new-prof-path" type="text" class="text-input" placeholder="Default folder" readonly bind:value={newProfilePath} />
              <button type="button" class="button secondary small" on:click={pickNewProfileFolder}>Browse</button>
            </div>
          </div>
          <div>
            <label for="new-prof-org" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">Organization</label>
            <select id="new-prof-org" class="text-input" bind:value={newProfileOrg}>
              <option value="flat">Flat</option>
              <option value="by_device">By Device</option>
              <option value="by_type">By Type</option>
              <option value="by_date">By Date (YYYY-MM)</option>
            </select>
          </div>
          <div>
            <button type="button" class="button secondary small" on:click={addDestinationProfile}>Add Profile</button>
          </div>
        </div>
        {#if profileActionMsg}
          <span class="setting-hint" style="display:block; margin-top: var(--space-2xs);">{profileActionMsg}</span>
        {/if}
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>File Metadata & Timestamps</h4>
        <p>Control how received file attributes are written to your storage.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.preserveModTimes}
          />
          <div class="toggle-text-block">
            <strong>Preserve original file dates</strong>
            <span>Keep each received file’s original modification timestamp from the sender instead of setting it to the receive time.</span>
          </div>
        </label>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <div style="display: flex; align-items: center; justify-content: space-between; gap: var(--space-sm);">
          <div>
            <h4>Storage Headroom & Protection</h4>
            <p>Incoming transfers check available space and hold temporary reservations to prevent filling your disk.</p>
          </div>
          <button type="button" class="button secondary small" on:click={onRefreshStorage}>
            Refresh Space
          </button>
        </div>
      </div>

      <div class="setting-row">
        {#if storageStatus}
          <div class="storage-card">
            <div class="storage-card-head">
              <span class="status-tag {storageStatus.status === 'critical' ? 'fail' : storageStatus.status === 'low' ? 'warn' : storageStatus.available ? 'ready' : 'neutral'}">
                {#if !storageStatus.available}
                  Storage Unknown
                {:else if storageStatus.status === 'critical'}
                  Critical Space
                {:else if storageStatus.status === 'low'}
                  Low Disk Space
                {:else}
                  Healthy
                {/if}
              </span>
              <span class="storage-target-note">
                {storageStatus.targetExists ? 'Directory ready' : 'Directory created on first transfer'}
                {#if storageStatus.probeDir && !storageStatus.targetExists}
                 , Checking parent <code>{storageStatus.probeDir}</code>
                {/if}
              </span>
            </div>

            {#if storageStatus.available}
              {@const usedPct = storageStatus.totalBytes > 0 ? Math.min(100, Math.round((storageStatus.usedBytes / storageStatus.totalBytes) * 100)) : 0}
              <div class="storage-bar-track" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={usedPct}>
                <div class="storage-bar-fill {storageStatus.status}" style="transform: scaleX({usedPct / 100});"></div>
              </div>

              <div class="storage-metrics-grid tabular">
                <div>
                  <span class="metric-label">Available Headroom</span>
                  <strong>{formatBytes(storageStatus.headroomBytes)}</strong>
                </div>
                <div>
                  <span class="metric-label">OS Free Space</span>
                  <strong>{formatBytes(storageStatus.freeBytes)}</strong>
                </div>
                <div>
                  <span class="metric-label">Active Reservations</span>
                  <strong>{formatBytes(storageStatus.reservedBytes)}</strong>
                </div>
                <div>
                  <span class="metric-label">Total Volume</span>
                  <strong>{formatBytes(storageStatus.totalBytes)}</strong>
                </div>
              </div>
            {:else}
              <p class="setting-hint">
                Disk capacity metrics are unavailable for this filesystem{storageStatus.error ? ` (${storageStatus.error})` : ''}. Transfers remain permitted, with OS write-error protection active.
              </p>
            {/if}
          </div>
        {:else}
          <span class="setting-hint">Checking disk headroom…</span>
        {/if}
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <div style="display: flex; align-items: center; justify-content: space-between; gap: var(--space-sm);">
          <div>
            <h4>Transfer History Retention</h4>
            <p>Automatically prune old transfer history metadata to keep storage bounded. Your actual received and shared files are never deleted.</p>
          </div>
          <button type="button" class="button secondary small" disabled={pruningHistory} on:click={handlePruneHistoryNow}>
            {pruningHistory ? 'Pruning…' : 'Prune Now'}
          </button>
        </div>
      </div>

      <div class="setting-row" style="display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: var(--space-sm);">
        <div>
          <label for="retention-days" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Keep history records for</label>
          <select id="retention-days" class="text-input" bind:value={settingsState.historyRetentionDays}>
            <option value={30}>30 days</option>
            <option value={90}>90 days (Default)</option>
            <option value={180}>180 days</option>
            <option value={365}>1 year</option>
            <option value={0}>Forever (unlimited age)</option>
          </select>
        </div>

        <div>
          <label for="retention-max" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Maximum stored records</label>
          <select id="retention-max" class="text-input" bind:value={settingsState.historyMaxRecords}>
            <option value={1000}>1,000 records</option>
            <option value={5000}>5,000 records (Default)</option>
            <option value={10000}>10,000 records</option>
            <option value={25000}>25,000 records</option>
            <option value={0}>Unlimited</option>
          </select>
        </div>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>File Conflict Policy (Personal Transfers)</h4>
        <p>Choose how Flitnix handles incoming files whose names already exist in the receive directory.</p>
      </div>
      <div class="setting-row">
        <label for="conflict-policy-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">When a filename already exists</label>
        <select id="conflict-policy-select" class="text-input" bind:value={settingsState.conflictPolicy}>
          <option value="keep_both">Keep Both, rename incoming duplicates safely (Default)</option>
          <option value="skip_identical">Skip Identical, preflight size + SHA-256 check skips identical files</option>
          <option value="ask">Ask, highlight duplicates in Approval Inbox before accepting</option>
          <option value="overwrite">Overwrite Existing, replace matching regular files (Opt-in)</option>
        </select>
        {#if settingsState.conflictPolicy === 'overwrite'}
          <span class="setting-hint" style="display: block; margin-top: var(--space-2xs); color: var(--warning-text);">
            Overwrite replaces existing regular files atomically inside the receive folder. Symlinks and directories are always refused.
          </span>
        {/if}
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Adaptive Transfer Concurrency</h4>
        <p>Optimize small-file batch speed with bounded parallel streams while keeping large files sequential.</p>
      </div>
      <div class="setting-row" style="display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: var(--space-sm);">
        <div>
          <label for="concurrency-mode-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Concurrency mode</label>
          <select id="concurrency-mode-select" class="text-input" bind:value={settingsState.transferConcurrencyMode}>
            <option value="auto">Auto (Recommended), parallel small files, sequential large files</option>
            <option value="manual">Manual, fixed upper stream count</option>
          </select>
        </div>
        <div>
          <label for="concurrency-streams-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Concurrent streams (1–4)</label>
          <select id="concurrency-streams-select" class="text-input" bind:value={settingsState.transferConcurrency}>
            <option value={1}>1 stream (Sequential)</option>
            <option value={2}>2 streams</option>
            <option value={3}>3 streams</option>
            <option value={4}>4 streams (Default cap)</option>
          </select>
        </div>
      </div>
      <div class="setting-row" style="margin-top: var(--space-xs);">
        <span class="setting-hint">
          Currently tracking {historyTotalRecords} record(s) ({formatBytes(historyStoreSizeBytes)}).
          {#if pruneMessage}, <strong>{pruneMessage}</strong>{/if}
        </span>
      </div>
    </div>

  <!-- SECTION 3: NETWORK -->
  {:else if activeSection === 'network'}
    <div class="settings-card-body">
      <div class="card-section-head">
        <h4>Preferred Network Interface</h4>
        <p>Choose the network adapter used for pairing and file transfers, or let Flitnix select automatically.</p>
      </div>

      <div class="setting-row">
        <div style="display: flex; gap: var(--space-xs); align-items: center; max-width: 580px;">
          <select id="iface-select" class="text-input" bind:value={settingsState.preferredInterface}>
            <option value="">Automatic Selection (Recommended)</option>
            {#each uniqueInterfaces as iface (iface.name)}
              <option value={iface.name}>
                {iface.friendlyName || iface.name} ({iface.ip}{iface.family ? `, ${iface.family}` : ''})
              </option>
            {/each}
            {#if settingsState.preferredInterface && !uniqueInterfaces.some(i => i.name === settingsState.preferredInterface)}
              <option value={settingsState.preferredInterface}>
                {settingsState.preferredInterface} (Currently unavailable)
              </option>
            {/if}
          </select>
          <button
            type="button"
            class="button secondary small"
            on:click={onRefreshNetwork}
            disabled={refreshingNetwork}
            title="Refresh network status"
            aria-label="Refresh network status"
            style="white-space: nowrap; display: inline-flex; align-items: center; gap: var(--space-2xs);"
          >
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" class:spinning={refreshingNetwork} aria-hidden="true">
              <path d="M21.5 2v6h-6M21.34 15.57a10 10 0 1 1-.57-8.38l5.67-5.67"/>
            </svg>
            {refreshingNetwork ? 'Refreshing…' : 'Refresh'}
          </button>
        </div>
        {#if networkState?.status === 'selected_unavailable' && networkState?.error}
          <div class="setting-hint" style="color: var(--warning-text); margin-top: var(--space-2xs);">
            {networkState.error}
          </div>
        {/if}
        <span class="setting-hint">Flitnix automatically chooses the active LAN/Wi-Fi adapter when set to Automatic.</span>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Bandwidth Limiting</h4>
        <p>Keep Unlimited (default) for maximum wire speed, or cap upload/download throughput to share network headroom.</p>
      </div>
      <div class="setting-row" style="display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: var(--space-sm);">
        <div>
          <label for="bw-upload-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Incoming upload limit (Phone/Peer → Desktop)</label>
          <select
            id="bw-upload-select"
            class="text-input"
            value={[0, 5242880, 20971520].includes(settingsState.uploadBandwidthLimitBps || 0) ? (settingsState.uploadBandwidthLimitBps || 0) : -1}
            on:change={(e) => {
              const v = Number((e.currentTarget as HTMLSelectElement).value)
              settingsState.uploadBandwidthLimitBps = v === -1 ? (settingsState.uploadBandwidthLimitBps || 524288) : v
            }}
          >
            <option value={0}>Unlimited (Default, Max Speed)</option>
            <option value={5242880}>5 MB/s</option>
            <option value={20971520}>20 MB/s</option>
            <option value={-1}>Custom (KB/s)</option>
          </select>
          {#if ![0, 5242880, 20971520].includes(settingsState.uploadBandwidthLimitBps || 0)}
            <div style="display:flex; align-items:center; gap: var(--space-xs); margin-top: var(--space-xs);">
              <input
                type="number"
                class="text-input"
                min="128"
                step="128"
                aria-label="Custom upload limit in KB per second"
                value={Math.round((settingsState.uploadBandwidthLimitBps || 524288) / 1024)}
                on:input={(e) => {
                  const kbps = Math.max(128, Number((e.currentTarget as HTMLInputElement).value) || 128)
                  settingsState.uploadBandwidthLimitBps = kbps * 1024
                }}
              />
              <span class="setting-hint">KB/s</span>
            </div>
          {/if}
        </div>
        <div>
          <label for="bw-download-select" class="info-label" style="display: block; margin-bottom: var(--space-2xs);">Outgoing download limit (Desktop → Phone)</label>
          <select
            id="bw-download-select"
            class="text-input"
            value={[0, 5242880, 20971520].includes(settingsState.downloadBandwidthLimitBps || 0) ? (settingsState.downloadBandwidthLimitBps || 0) : -1}
            on:change={(e) => {
              const v = Number((e.currentTarget as HTMLSelectElement).value)
              settingsState.downloadBandwidthLimitBps = v === -1 ? (settingsState.downloadBandwidthLimitBps || 524288) : v
            }}
          >
            <option value={0}>Unlimited (Default, Max Speed)</option>
            <option value={5242880}>5 MB/s</option>
            <option value={20971520}>20 MB/s</option>
            <option value={-1}>Custom (KB/s)</option>
          </select>
          {#if ![0, 5242880, 20971520].includes(settingsState.downloadBandwidthLimitBps || 0)}
            <div style="display:flex; align-items:center; gap: var(--space-xs); margin-top: var(--space-xs);">
              <input
                type="number"
                class="text-input"
                min="128"
                step="128"
                aria-label="Custom download limit in KB per second"
                value={Math.round((settingsState.downloadBandwidthLimitBps || 524288) / 1024)}
                on:input={(e) => {
                  const kbps = Math.max(128, Number((e.currentTarget as HTMLInputElement).value) || 128)
                  settingsState.downloadBandwidthLimitBps = kbps * 1024
                }}
              />
              <span class="setting-hint">KB/s</span>
            </div>
          {/if}
        </div>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Desktop &amp; CLI Transport Security</h4>
        <p>Control cryptographic requirements for desktop-to-desktop and CLI peer transfers.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.requireEncryptedTransport}
          />
          <div class="toggle-text-block">
            <strong>Require Encrypted Transport for Desktop/CLI</strong>
            <span>Refuses unencrypted HTTP peer connections and never silently falls back if TLS 1.3 or Ed25519 certificate pinning cannot be verified. Incompatible with legacy peers lacking TLS 1.3.</span>
          </div>
        </label>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Optional Local HTTPS for Browser &amp; Mobile PWA</h4>
        <p>Enable an opt-in Local Root CA so mobile browsers can connect over TLS 1.3 (required on non-localhost LAN addresses for PWA Share Target and Wake Lock). Plain Local HTTP remains available for zero-friction guest QR scans.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.localHttpsEnabled}
          />
          <div class="toggle-text-block">
            <strong>Enable Local HTTPS (TLS 1.3) alongside Local HTTP</strong>
            <span>Serves a Local CA-signed certificate bound to your LAN IP and <code>{localHttpsStatus?.mdnsHostname || 'flitnix-<host>.local'}</code> on port 43821. Save settings to apply.</span>
          </div>
        </label>
      </div>

      <div class="setting-row" style="margin-top: var(--space-xs);">
        <div class="storage-card">
          <div class="storage-card-head">
            <span class="status-tag {localHttpsStatus?.active ? 'ready' : localHttpsStatus?.enabled ? 'warn' : 'neutral'}">
              {#if localHttpsStatus?.active}
                Local HTTPS Active (TLS 1.3)
              {:else if localHttpsStatus?.enabled}
                Local HTTPS Enabled (Starts with Session)
              {:else}
                Local HTTP Mode (Default)
              {/if}
            </span>
            {#if localHttpsStatus?.mdnsHostname}
              <span class="storage-target-note monospace">{localHttpsStatus.mdnsHostname}</span>
            {/if}
          </div>

          {#if localHttpsStatus?.caSha256}
            <p class="setting-hint" style="margin-top: var(--space-2xs);">
              Local Root CA SHA-256: <code style="word-break: break-all;">{localHttpsStatus.caSha256}</code>
            </p>
          {/if}
          {#if localHttpsStatus?.httpsUrl}
            <p class="setting-hint" style="margin-top: var(--space-2xs);">
              HTTPS Origin: <code>{localHttpsStatus.httpsUrl}</code>
              {#if localHttpsStatus.mdnsHttpsUrl}, mDNS: <code>{localHttpsStatus.mdnsHttpsUrl}</code>{/if}
            </p>
          {/if}
          <p class="setting-hint" style="margin-top: var(--space-2xs);">
            Without trusting the Local Root CA on your phone/browser, browsers show a certificate warning on HTTPS. For zero-install guests, keep using the standard Local HTTP QR code.
          </p>

          <div style="display: flex; flex-wrap: wrap; gap: var(--space-xs); margin-top: var(--space-xs);">
            <button type="button" class="button secondary small" disabled={workingHttpsAction} on:click={handleExportLocalCA}>
              Export Local Root CA (.crt)
            </button>
            {#if localHttpsStatus?.hasCa}
              <button type="button" class="button ghost small" disabled={workingHttpsAction} on:click={handleRemoveLocalCA}>
                Remove Local CA &amp; Disable
              </button>
            {/if}
          </div>

          {#if httpsActionMessage}
            <p class="setting-hint" style="color: var(--success); margin-top: var(--space-xs);">{httpsActionMessage}</p>
          {/if}
          {#if httpsActionError}
            <p class="setting-hint" style="color: var(--danger); margin-top: var(--space-xs);">{httpsActionError}</p>
          {/if}
        </div>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Remote WebRTC Mode &amp; Self-Hosted Relay (Optional)</h4>
        <p>Disabled by default. Enable only when devices are on separate networks or Wi-Fi Client Isolation blocks direct LAN transfers.</p>
      </div>

      <div class="setting-row">
        <label class="toggle-control-label">
          <input
            type="checkbox"
            bind:checked={settingsState.remoteModeEnabled}
          />
          <div class="toggle-text-block">
            <strong>Enable Optional WebRTC / Self-Hosted Relay Fallback</strong>
            <span>Normal LAN transfers always bypass WebRTC for maximum speed. When enabled, you must supply your own signaling relay URL; Flitnix never selects third-party STUN/TURN servers automatically.</span>
          </div>
        </label>
      </div>

      <div class="setting-row">
        <div class="storage-card" style="display: flex; flex-direction: column; gap: var(--space-xs);">
          <div class="storage-card-head">
            <span class="status-tag {remoteStatus?.active ? 'ready' : settingsState.remoteModeEnabled ? 'warn' : 'neutral'}">
              {#if remoteStatus?.active}
                Relay Connected ({remoteStatus.connectedPeers || 0} peer(s))
              {:else if settingsState.remoteModeEnabled}
                Enabled (Starts with Session)
              {:else}
                Disabled (LAN-Only Default)
              {/if}
            </span>
            {#if remoteStatus?.roomId}
              <span class="storage-target-note monospace">Room: {remoteStatus.roomId.slice(0, 12)}…</span>
            {/if}
          </div>

          <p class="setting-hint" style="margin: 0;">
            <strong>Privacy Notice:</strong> Signaling and TURN servers observe connection metadata (IP addresses, timestamps, and room IDs) to route ICE/WebRTC traffic. Relay servers never store files, and all payloads remain end-to-end encrypted (DTLS + X25519/XSalsa20-Poly1305 with SAS verification).
          </p>

          <div style="display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: var(--space-xs);">
            <div>
              <label for="remote-signaling-url" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">Self-Hosted Signaling URL</label>
              <input
                id="remote-signaling-url"
                type="url"
                class="text-input"
                placeholder="wss://relay.example.com/ws"
                bind:value={settingsState.signalingUrl}
              />
            </div>
            <div>
              <label for="remote-signaling-token" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">Signaling Auth Token (Optional)</label>
              <input
                id="remote-signaling-token"
                type="password"
                class="text-input"
                placeholder="Optional relay Bearer token"
                bind:value={settingsState.signalingAuthToken}
              />
            </div>
            <div>
              <label for="remote-stun-input" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">STUN Server URLs (Comma-separated)</label>
              <input
                id="remote-stun-input"
                type="text"
                class="text-input"
                placeholder="stun:relay.example.com:3478"
                value={stunInputText}
                on:input={(e) => {
                  const raw = (e.currentTarget as HTMLInputElement).value
                  stunInputText = raw
                  settingsState.stunUrls = raw.split(',').map((x) => x.trim()).filter(Boolean)
                }}
              />
            </div>
            <div>
              <label for="remote-turn-input" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">TURN Relay URLs (Comma-separated)</label>
              <input
                id="remote-turn-input"
                type="text"
                class="text-input"
                placeholder="turn:relay.example.com:3478?transport=udp"
                value={turnInputText}
                on:input={(e) => {
                  const raw = (e.currentTarget as HTMLInputElement).value
                  turnInputText = raw
                  settingsState.turnUrls = raw.split(',').map((x) => x.trim()).filter(Boolean)
                }}
              />
            </div>
            <div>
              <label for="remote-turn-user" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">TURN Username (Optional)</label>
              <input
                id="remote-turn-user"
                type="text"
                class="text-input"
                placeholder="TURN username"
                bind:value={settingsState.turnUsername}
              />
            </div>
            <div>
              <label for="remote-turn-pass" class="info-label" style="display:block; margin-bottom: var(--space-2xs);">TURN Credential (Optional)</label>
              <input
                id="remote-turn-pass"
                type="password"
                class="text-input"
                placeholder="TURN password"
                bind:value={settingsState.turnCredential}
              />
            </div>
          </div>
          {#if remoteStatus?.lastError}
            <p class="setting-hint" style="color: var(--danger); margin: 0;">Last relay status error: {remoteStatus.lastError}</p>
          {/if}
        </div>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Pinned Peer Identities (TOFU Recovery)</h4>
        <p>Pinned Ed25519 peer certificates from Desktop-to-Desktop and CLI transfers. Remove an entry only after verifying a legitimate host key rotation.</p>
      </div>

      <div class="setting-row">
        {#if knownHosts.length === 0}
          <span class="setting-hint">No pinned peer host identities stored in <code>known_hosts.json</code> yet.</span>
        {:else}
          <div class="storage-card" style="display: flex; flex-direction: column; gap: var(--space-xs);">
            {#each knownHosts as kh (kh.hostId)}
              <div style="display: flex; align-items: center; justify-content: space-between; gap: var(--space-sm); padding: var(--space-2xs) 0; border-bottom: 1px solid var(--border-base);">
                <div>
                  <strong>{kh.name || 'Pinned Peer'}</strong>
                  {#if kh.lastAddress}<span class="setting-hint">, {kh.lastAddress}</span>{/if}
                  <div class="setting-hint monospace">ID: {kh.hostId.slice(0, 16)}…</div>
                </div>
                <button type="button" class="button ghost small" on:click={() => handleRemoveKnownHost(kh.hostId)}>
                  Remove Pin
                </button>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    </div>

  <!-- SECTION 4: APPEARANCE -->
  {:else if activeSection === 'appearance'}
    <div class="settings-card-body">
      <div class="card-section-head">
        <h4>Color Scheme & Theme</h4>
        <p>Choose the color scheme for the Flitnix desktop interface.</p>
      </div>

      <div class="theme-cards-grid">
        <button
          type="button"
          class="theme-card"
          class:active={settingsState.theme === 'system'}
          on:click={() => { settingsState.theme = 'system'; applyTheme('system'); }}
        >
          <div class="theme-icon">C</div>
          <strong>System Default</strong>
          <span>Automatically matches your OS dark or light appearance</span>
        </button>

        <button
          type="button"
          class="theme-card"
          class:active={settingsState.theme === 'light'}
          on:click={() => { settingsState.theme = 'light'; applyTheme('light'); }}
        >
          <div class="theme-icon"></div>
          <strong>Light Theme</strong>
          <span>Clean Slate light surface with high-contrast text</span>
        </button>

        <button
          type="button"
          class="theme-card"
          class:active={settingsState.theme === 'dark'}
          on:click={() => { settingsState.theme = 'dark'; applyTheme('dark'); }}
        >
          <div class="theme-icon">D</div>
          <strong>Dark Theme</strong>
          <span>Deep Slate dark background optimized for night workflows</span>
        </button>
      </div>

      <div class="card-section-head" style="margin-top: var(--space-lg);">
        <h4>Display Language</h4>
        <p>Interface display language.</p>
      </div>

      <div class="setting-row">
        <div style="max-width: 320px;">
          <select id="language-select" class="text-input" bind:value={settingsState.locale}>
            <option value="system">System Default (English)</option>
            <option value="en">English (US)</option>
          </select>
        </div>
      </div>
    </div>

  <!-- SECTION 5: ABOUT & UPDATES -->
  {:else if activeSection === 'about'}
    <div class="settings-card-body">
      <div class="about-hero-box">
        <img src={logoUrl} alt="Flitnix Logo" class="about-logo-img" />
        <div class="about-meta-col">
          <h3>Flitnix</h3>
          <p>High-speed, private, offline-first local network file transfer.</p>
          <p class="about-subline">Optional advanced modes: self-hosted WebRTC relay, watch-folder sync, media optimization, mini drop zone &amp; device ping.</p>
          <span class="version-tag monospace">
            {appVersionInfo ? `Version ${appVersionInfo.version}` : 'Version 0.3.4.1'}
          </span>
        </div>
      </div>

      <div class="about-details-grid">
        <!-- Update Subsystem Card -->
        <div class="about-subcard">
          <span class="subcard-title">Software Updates</span>
          <p>Check for official signed releases with SHA-256 and Ed25519 verification.</p>
          <div class="update-action-row">
            <button type="button" class="button primary small" on:click={openUpdateModal}>
              {updateAvailableBadge ? 'Update Available, Review' : 'Check for Updates'}
            </button>
            <span class="update-subtext">Queries GitHub Releases directly</span>
          </div>
        </div>

        <!-- Open Source & Security Card -->
        <div class="about-subcard">
          <span class="subcard-title">Privacy & Security Guarantee</span>
          <p>Zero cloud intermediaries, zero telemetry tracking, and zero external servers. All data streams strictly within your local network or mobile hotspot.</p>
          <div class="about-links-row">
            <button
              type="button"
              class="button ghost small"
              on:click={() => openExternalURL('https://github.com/RobinMillford/flitnix')}
            >
              GitHub Repository </button>
          </div>
        </div>
      </div>
    </div>
  {/if}

  <!-- Persistent Settings Action Bar -->
  <div class="settings-action-bar">
    <button
      type="button"
      class="button primary"
      disabled={savingSettings}
      on:click={handleSaveSettings}
    >
      {savingSettings ? 'Saving Preferences…' : 'Save Preferences'}
    </button>
    <button
      type="button"
      class="button ghost"
      on:click={handleResetSettings}
    >
      Reset to Defaults
    </button>
  </div>
</div>

<style>
  .settings-view-container {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    width: 100%;
  }

  .settings-alert {
    padding: var(--space-sm) var(--space-md);
    border-radius: 0;
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    font-size: 13px;
  }

  .settings-alert.success {
    background: var(--success-subtle);
    border: 1px solid var(--success-border);
    color: var(--success);
  }

  .settings-alert.error {
    background: var(--danger-subtle);
    border: 1px solid var(--danger-border);
    color: var(--danger);
  }

  /* SEGMENTED NAVIGATION */
  .settings-nav-bar {
    display: flex;
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-2xs);
    gap: var(--space-2xs);
    overflow-x: auto;
    box-shadow: none;
  }

  .settings-nav-tab {
    display: inline-flex;
    align-items: center;
    gap: var(--space-xs);
    padding: var(--space-xs) var(--space-md);
    border-radius: 0;
    background: transparent;
    border: none;
    font-size: 13px;
    font-weight: 500;
    color: var(--text-secondary);
    cursor: pointer;
    white-space: nowrap;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
    position: relative;
  }

  .settings-nav-tab:hover {
    color: var(--text-primary);
    background: var(--bg-surface-hover);
  }

  .settings-nav-tab.active {
    background: var(--accent);
    color: var(--accent-text);
  }

  .tab-update-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--danger);
  }

  /* CARD BODY */
  .settings-card-body {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-lg) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .card-section-head h4 {
    margin: 0 0 var(--space-2xs);
    font-size: 16px;
    font-weight: 500;
  }

  .card-section-head p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
  }

  .setting-row {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .toggle-control-label {
    display: flex;
    align-items: flex-start;
    gap: var(--space-sm);
    cursor: pointer;
    padding: var(--space-2xs) 0;
  }

  .toggle-control-label input {
    width: 18px;
    height: 18px;
    margin-top: var(--space-3xs);
    accent-color: var(--accent);
    cursor: pointer;
  }

  .toggle-text-block strong {
    display: block;
    font-size: 13.5px;
    color: var(--text-primary);
  }

  .toggle-text-block span {
    display: block;
    font-size: 12px;
    color: var(--text-secondary);
    line-height: 1.4;
    margin-top: var(--space-3xs);
  }

  .info-block {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    font-size: 13px;
  }

  .path-control-box {
    display: flex;
    gap: var(--space-xs);
    align-items: center;
    flex-wrap: wrap;
  }

  .path-control-box input {
    flex: 1;
    min-width: 280px;
  }

  .path-btn-group {
    display: flex;
    gap: var(--space-xs);
  }

  .setting-hint {
    font-size: 11.5px;
    color: var(--text-muted);
  }

  /* THEME CARDS */
  .theme-cards-grid {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: var(--space-sm);
  }

  @media (max-width: 700px) {
    .theme-cards-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .theme-card {
    background: var(--bg-surface-elevated);
    border: 1.5px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md);
    text-align: left;
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
  }

  .theme-card:hover {
    border-color: var(--accent);
  }

  .theme-card.active {
    border-color: var(--accent);
    background: var(--bg-surface-selected);
  }

  .theme-icon {
    font-size: 24px;
  }

  .theme-card strong {
    font-size: 13.5px;
    color: var(--text-primary);
  }

  .theme-card span {
    font-size: 11.5px;
    color: var(--text-secondary);
    line-height: 1.35;
  }

  /* ABOUT HERO */
  .about-hero-box {
    display: flex;
    align-items: center;
    gap: var(--space-md);
    padding: var(--space-md);
    background: var(--bg-surface-elevated);
    border-radius: 0;
    border: 1px solid var(--border-subtle);
  }

  .about-logo-img {
    width: 52px;
    height: 52px;
    object-fit: contain;
  }

  .about-meta-col h3 {
    margin: 0;
    font-size: 18px;
    font-weight: 500;
  }

  .about-meta-col p {
    margin: var(--space-3xs) 0 var(--space-2xs);
    font-size: 12.5px;
    color: var(--text-secondary);
  }

  .about-meta-col .about-subline {
    font-size: 11.5px;
    color: var(--text-muted);
    max-width: 34rem;
  }

  .version-tag {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--accent);
    background: var(--accent-subtle);
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
  }

  .about-details-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 1fr;
    gap: var(--space-md);
  }

  @media (max-width: 700px) {
    .about-details-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .about-subcard {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    padding: var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .subcard-title {
    font-size: 13.5px;
    font-weight: 500;
  }

  .about-subcard p {
    margin: 0;
    font-size: 12px;
    color: var(--text-secondary);
    line-height: 1.4;
  }

  .update-action-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    margin-top: auto;
  }

  .update-subtext {
    font-size: 11px;
    color: var(--text-muted);
  }

  /* ACTION BAR */
  .settings-action-bar {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-sm) var(--space-lg);
    display: flex;
    justify-content: space-between;
    align-items: center;
    box-shadow: none;
  }

  .storage-card {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-sm) var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .storage-card-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-xs);
    flex-wrap: wrap;
  }

  .storage-target-note {
    font-size: 11.5px;
    color: var(--text-secondary);
  }

  .storage-bar-track {
    width: 100%;
    height: 8px;
    border-radius: 0;
    background: var(--bg-app);
    overflow: hidden;
    border: 1px solid var(--border-subtle);
  }

  .storage-bar-fill {
    height: 100%;
    background: var(--accent);
    border-radius: 0;
    transition: transform var(--dur-short) var(--ease-out);
    transform-origin: left center;
  }

  .storage-bar-fill.low {
    background: var(--warning, var(--color-warning));
  }

  .storage-bar-fill.critical {
    background: var(--danger, var(--color-error));
  }

  .storage-metrics-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
    gap: var(--space-sm);
  }

  .storage-metrics-grid div {
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .metric-label {
    font-size: 11px;
    color: var(--text-muted);
  }

  .storage-metrics-grid strong {
    font-size: 13.5px;
  }
</style>
