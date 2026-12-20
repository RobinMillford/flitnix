<script lang="ts">
  import { onMount } from 'svelte'
  import { t, setLocale, tFn } from './i18n'
  import { main } from '../wailsjs/go/models'
  import type { netenv, doctor, guest, audit, devices, power, version, update, transfer, session, discovery, client, clipboard } from '../wailsjs/go/models'
  import { OnFileDrop, OnFileDropOff, EventsOn, EventsOff } from '../wailsjs/runtime/runtime.js'
  const logoUrl = '/appicon.png'
  import { createRefreshScheduler } from './refreshScheduler'
  import { createDesktopEventCoalescer, type DesktopRealtimeEvent } from './realtimeEvents'
  import ConnectionDoctorModal from './components/ConnectionDoctorModal.svelte'
  import UpdateModal from './components/UpdateModal.svelte'
  import Toast from './components/Toast.svelte'
  import { formatBytes } from './utils'

  // Dedicated Views
  import PersonalTransferView from './views/PersonalTransferView.svelte'
  import ComputerSharingView from './views/ComputerSharingView.svelte'
  import GuestDropBoxView from './views/GuestDropBoxView.svelte'
  import TemplatesView from './views/TemplatesView.svelte'
  import TrustedDevicesView from './views/TrustedDevicesView.svelte'
  import TransferHistoryView from './views/TransferHistoryView.svelte'
  import AuditHistoryView from './views/AuditHistoryView.svelte'
  import SettingsView from './views/SettingsView.svelte'

  import {
    StartSession, StartSessionWithConfig, EndSession, ListSessions, ListPendingUploads, RecentUploads,
    RecentDownloads, ApproveUpload, RejectUpload, CancelUpload, DiscardUpload,
    ListPendingBatches, ListBatches, ApproveBatch, RejectBatch, CancelBatch,
    PauseBatch, ResumeBatch, DiscardBatch, ApproveBatchWithPolicy,
    PauseQueue, ResumeQueue, IsQueuePaused,
    PauseBatchItem, ResumeBatchItem, PrioritizeBatchItemNext, PrioritizeBatchNext, ReorderBatchItems,
    PickFilesForSharing, PickFolderForSharing, AddDroppedSources,
    ListSharedFiles, ListSharedSources, RevokeSharedFile, RevokeSharedSource, ReceiveDirectory,
    ListNetworkInterfaces, SessionQR, SessionHTTPSQR, ServerAddress, GetNetworkState, RefreshNetwork,
    GetLocalHTTPSStatus, GetSessionShortCode, RegenerateSessionShortCode,
    GetClipboardSyncStatus, SetClipboardSyncEnabled, SetClipboardSyncPaused,
    StartGuestRoomWithConfig, GetGuestRoomState, ApproveGuest, RejectGuest, RevokeGuest,
    ApproveGuestUpload, RejectGuestUpload, EndGuestRoom, PickGuestDestination, OpenGuestFolder,
    PickGuestSharePaths, AddGuestSharedPaths, RemoveGuestSharedSource,
    PickExportDestination, ExportGuestCollection,
    ListGuestPresets, ListGuestTemplates, SaveGuestTemplate, DeleteGuestTemplate, DuplicateGuestTemplate, StartGuestRoomFromTemplate,
    ListAuditEvents, ClearAuditHistory,
    RunConnectionDiagnostics, SendTextMessage, ListTextMessages, ClearTextMessages,
    ListTrustedDevices, RemoveTrustedDevice, SetDeviceAutoApprove, SetDevicePolicy,
    ApprovePairing, DenyPairing, GetPairingStatus, ReArmPairing,
    GetVisibilityState, SetVisibilityMode, SetQRSharingPaused, RevokeAllSessions,
    GetLocalPeerInfo, EnsurePeerServer, EnsurePeerSessionShortCode, ListNearbyPeers, TriggerNearbyScan,
    PickFilesForPeer, PickFolderForPeer, ConnectAndSendToPeer, PairWithPeer,
    InspectPeerTarget, ListPeerTransfers, CancelPeerTransfer, ClearCompletedPeerTransfers,
    ResolvePeerPairingSAS,
    GetSettings, SaveSettings, ResetSettings, SelectDownloadDirectory, OpenDownloadFolder,
    GetStorageStatus, SleepInhibition, GetAppVersion, CheckForUpdates,
    ResolveRemoteSAS,
    EnterCompactMode, ExitCompactMode, SetCompactAlwaysOnTop,
    PingConnectedDevices, IsPingAlertsMuted, SetPingAlertsMuted
  } from '../wailsjs/go/main/App.js'

  const validTabs = ['personal', 'computers', 'guest', 'templates', 'devices', 'history', 'audit', 'settings'] as const
  type TabName = typeof validTabs[number]

  function getInitialTab(): TabName {
    if (typeof window !== 'undefined') {
      const q = new URLSearchParams(window.location.search).get('tab') as TabName
      if (q && validTabs.includes(q)) return q
    }
    return 'personal'
  }

  function getInitialTheme(): string {
    if (typeof window !== 'undefined') {
      const t = new URLSearchParams(window.location.search).get('theme')
      if (t === 'dark' || t === 'light') return t
    }
    return 'system'
  }

  function applyTheme(theme: string): void {
    if (typeof document !== 'undefined') {
      if (theme === 'dark' || theme === 'light') {
        document.documentElement.setAttribute('data-theme', theme)
      } else {
        document.documentElement.removeAttribute('data-theme')
      }
    }
  }

  if (typeof document !== 'undefined') {
    applyTheme(getInitialTheme())
  }

  let activeTab: TabName = getInitialTab()
  let trustedDevices: devices.Device[] = []
  let loadingDevices = false
  let pairingStatus: devices.PairingStatusView | null = null
  let pairingActionLoading = false
  let rearmingLoading = false
  let sleepInhibition: power.Status | null = null
  let storageStatus: transfer.StorageStatus | null = null
  let visibilityState: devices.VisibilityState | null = null
  let shortCode: session.ShortCodeView | null = null
  let clipboardStatus: clipboard.StatusView | null = null

  // Desktop-to-Desktop (Computer Sharing) state
  let localPeerInfo: main.LocalPeerInfo | null = null
  let nearbyPeers: discovery.Peer[] = []
  let peerTransfers: main.PeerTransferJob[] = []
  let peerStagedPaths: string[] = []
  let scanningPeers = false
  let sendingToPeer = false
  let pairingSasPrompt: main.PeerPairSASPrompt | null = null

  // Persistent Settings state
  let settingsState: main.SettingsView = main.SettingsView.createFrom({
    version: 8,
    theme: getInitialTheme(),
    locale: 'system',
    downloadDir: '',
    effectiveDir: '',
    autoStartSession: false,
    preserveModTimes: true,
    preferredInterface: '',
    minimizeToTray: true,
    launchOnLogin: false,
    traySupported: false,
    autostartSupported: false,
    notificationsEnabled: true,
    quietMode: false,
    hideNotificationFilenames: false,
    notifyIncomingTransfers: true,
    notifyCompletedTransfers: true,
    notifyFailedTransfers: true,
    notifyQuickText: true,
    notifyPairingRequests: true,
    notifyGuestRequests: true,
    notificationsSupported: false,
    historyRetentionDays: 90,
    historyMaxRecords: 5000,
    requireEncryptedTransport: false,
    localHttpsEnabled: false,
    autoClipboardSync: false,
    conflictPolicy: 'keep_both',
    transferConcurrencyMode: 'auto',
    transferConcurrency: 4,
    organizationRule: 'flat',
    destinationProfiles: [],
    activeDestinationProfileId: '',
    uploadBandwidthLimitBps: 0,
    downloadBandwidthLimitBps: 0,
    remoteModeEnabled: false,
    signalingUrl: '',
    signalingAuthToken: '',
    stunUrls: [],
    turnUrls: [],
    turnUsername: '',
    turnCredential: ''
  })
  let requestedSettingsSection: 'general' | 'storage' | 'network' | 'appearance' | 'about' | null = null
  let remoteSasPrompt: { peerId: string; peerName: string; sasCode: string } | null = null
  let watchFoldersRevision = 0
  let compactState: main.CompactModeState = main.CompactModeState.createFrom({
    active: false,
    alwaysOnTop: false,
    savedWidth: 1024,
    savedHeight: 768,
    savedX: 0,
    savedY: 0,
    hasSavedPos: false
  })
  let pingMuted = false
  let incomingPingAlert: { senderName: string; message: string } | null = null

  async function enterMiniDropMode() {
    try {
      compactState = await EnterCompactMode(compactState.alwaysOnTop)
    } catch (e: any) {
      report(e)
    }
  }

  async function exitMiniDropMode() {
    try {
      compactState = await ExitCompactMode()
    } catch (e: any) {
      report(e)
    }
  }

  async function toggleCompactAlwaysOnTop(val: boolean) {
    try {
      compactState = await SetCompactAlwaysOnTop(val)
    } catch (e: any) {
      report(e)
    }
  }

  async function pingDevicesAction(targetId: string = '') {
    try {
      const res = await PingConnectedDevices(targetId)
      showToast(res.message, res.rateLimited ? 'warning' : res.delivered ? 'success' : 'info')
    } catch (e: any) {
      report(e)
    }
  }

  async function togglePingMuteAction() {
    try {
      pingMuted = await SetPingAlertsMuted(!pingMuted)
      if (pingMuted) incomingPingAlert = null
      showToast(pingMuted ? 'Device ping alerts muted' : 'Device ping alerts enabled', 'info')
    } catch (e: any) {
      report(e)
    }
  }
  let queuePaused = false
  let settingsSavedAlert = ''
  let settingsError = ''
  let savingSettings = false

  // Update & App Version state
  let appVersionInfo: version.Info | null = null
  let updateModalOpen = typeof window !== 'undefined' && new URLSearchParams(window.location.search).get('modal') === 'update'
  let updateAvailableBadge = false
  let updateCheckResult: update.CheckResult | null = null

  // Toast Notification state
  let toastMessage = ''
  let toastType: 'info' | 'success' | 'warning' | 'error' = 'info'

  function showToast(msg: string, type: 'info' | 'success' | 'warning' | 'error' = 'info'): void {
    toastMessage = msg
    toastType = type
  }

  function dismissToast(): void {
    toastMessage = ''
  }

  // Accessibility & live announcements
  let liveAnnouncement = ''
  let previousPendingTotal = -1

  const tabOrder: TabName[] = [
    'personal', 'computers', 'guest', 'templates', 'devices', 'history', 'audit', 'settings'
  ]

  function switchTab(target: TabName): void {
    activeTab = target
    if (target === 'templates') loadTemplates()
    else if (target === 'audit') loadAuditLogs()
    else if (target === 'devices') loadTrustedDevices()
    else if (target === 'settings') loadSettings()
  }

  function handleTabKeydown(e: KeyboardEvent): void {
    const currentIndex = tabOrder.indexOf(activeTab)
    if (currentIndex === -1) return
    let nextIndex = currentIndex

    if (e.key === 'ArrowRight') {
      e.preventDefault()
      nextIndex = (currentIndex + 1) % tabOrder.length
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault()
      nextIndex = (currentIndex - 1 + tabOrder.length) % tabOrder.length
    } else if (e.key === 'Home') {
      e.preventDefault()
      nextIndex = 0
    } else if (e.key === 'End') {
      e.preventDefault()
      nextIndex = tabOrder.length - 1
    } else {
      // Allow browser vertical scrolling on ArrowUp / ArrowDown in horizontal tablist
      return
    }

    const nextTab = tabOrder[nextIndex]
    switchTab(nextTab)
    const btn = document.getElementById(`tab-${nextTab}`)
    btn?.focus()
  }

  // Personal transfer state
  let sessions: main.SessionView[] = []
  let pending: main.UploadView[] = []
  let pendingBatches: main.BatchView[] = []
  let batches: main.BatchView[] = []
  let uploads: main.UploadView[] = []
  let downloads: main.DownloadView[] = []
  let files: main.SharedFileView[] = []
  let sources: main.SharedSourceView[] = []
  let receiveDir = ''
  let errorText = ''
  let starting = false
  let picking = false
  let pickingFolder = false
  let busy: Record<string, boolean> = {}
  let interfaces: netenv.View[] = []
  let loadingIfaces = false
  let refreshingNetwork = false
  let ifaceError = ''
  let selectedIp = ''
  let serverAddress = ''
  let localHttpsStatus: main.LocalHTTPSStatus | null = null
  let qrUseHttps = false
  let qrUrl = ''
  let qrError = ''
  let qrKey = ''
  let activeInterfaceName = ''
  let activeAddress = ''
  let networkRefreshGeneration = 0
  let disposed = false
  let networkState: netenv.NetworkState | null = null
  let historyRevision = 0
  const SESSION_PORT = '43821'

  // Quick Text state
  let textMessages: main.TextMessageView[] = []
  let textInput = ''
  let sendingText = false
  const knownTextMessageIds = new Set<string>()
  let textMessagesInitialized = false

  // Guest Drop Box state
  let guestRoomState: main.GuestRoomStateView | null = null
  let guestStarting = false
  let guestDestDir = ''
  let guestDurationMinutes = 60
  let guestCopiedLink = false
  let presets: guest.Preset[] = []
  let selectedPresetId = ''
  let guestTitle = 'Classroom Assignment'
  let guestDescription = 'Submit your assignment files. Provide your student ID and notes.'
  let guestCollisionPolicy: 'preserve_both' | 'reject' = 'preserve_both'
  let guestFormSchema: guest.FormField[] = []
  let guestMode: 'upload_only' | 'download_only' | 'two_way' = 'upload_only'
  let guestAutoApproveGuests = false
  let guestSharedPaths: string[] = []
  let guestPinCode = ''
  let guestMaxDownloads = 0
  let sessionPinCode = ''
  let sessionMaxDownloads = 0
  let sessionDurationMinutes = 0
  let exporting = false
  let exportSuccessMsg = ''

  // Templates state
  let templates: guest.Template[] = []
  let loadingTemplates = false

  // Audit Log state
  let auditEntries: audit.Entry[] = []
  let auditTotal = 0
  let auditLoading = false
  let auditFilterType = ''
  let auditFilterOutcome = ''

  // Connection Doctor state
  let doctorOpen = typeof window !== 'undefined' && new URLSearchParams(window.location.search).get('modal') === 'doctor'
  let doctorLoading = false
  let doctorReport: doctor.DiagnosticReport | null = null
  let doctorError = ''

  function stringOfError(err: unknown): string {
    if (err instanceof Error) return err.message
    if (typeof err === 'string') return err
    return String(err)
  }
  function setBusy(key: string, value: boolean): void {
    const next = { ...busy }
    if (value) next[key] = true
    else delete next[key]
    busy = next
  }
  function isBusy(key: string): boolean { return !!busy[key] }
  function report(err: unknown, key = '') {
    errorText = stringOfError(err)
    if (key) setBusy(key, false)
  }

  const refresh = createRefreshScheduler(
    () => Promise.all([
      ListSessions(), ListPendingUploads(), RecentUploads(), RecentDownloads(),
      ListSharedFiles(), ListSharedSources(), ReceiveDirectory(), ServerAddress(),
      ListPendingBatches(), ListBatches(), GetGuestRoomState(), GetPairingStatus(),
      SleepInhibition(), GetStorageStatus(), GetVisibilityState(),
      ListNearbyPeers(), ListPeerTransfers(), GetLocalPeerInfo(), GetLocalHTTPSStatus(), GetClipboardSyncStatus(), IsQueuePaused()
    ]),
    ([s, p, u, d, f, sourceList, dir, addr, b, allBatches, grState, pStatus, sleepStatus, stStatus, visState, peersList, peerJobs, localPeer, httpsSt, clipSt, qPaused]) => {
      sessions = s ?? []; pending = p ?? []; uploads = u ?? []; downloads = d ?? []
      files = f ?? []; sources = sourceList ?? []; pendingBatches = b ?? []
      batches = allBatches ?? []
      receiveDir = dir; serverAddress = addr ?? ''
      guestRoomState = grState ?? null
      pairingStatus = pStatus ?? null
      sleepInhibition = sleepStatus ?? null
      storageStatus = stStatus ?? null
      visibilityState = visState ?? null
      nearbyPeers = peersList ?? []
      peerTransfers = peerJobs ?? []
      localPeerInfo = localPeer ?? null
      localHttpsStatus = httpsSt ?? null
      clipboardStatus = clipSt ?? null
      queuePaused = !!qPaused
      if (!localHttpsStatus?.active && qrUseHttps) {
        qrUseHttps = false
      }
      if (!guestDestDir && dir) guestDestDir = dir

      const currentPendingTotal = (pending?.length ?? 0) + (pendingBatches?.length ?? 0) + (guestRoomState?.pendingUploads?.length ?? 0)
      if (previousPendingTotal >= 0 && currentPendingTotal > previousPendingTotal) {
        liveAnnouncement = tFn('announcements.newTransfer')
      }
      previousPendingTotal = currentPendingTotal

      if (!sessions.length) { qrKey = ''; qrUrl = ''; qrError = ''; shortCode = null }
      else if (!sessions.some((x) => x.key === qrKey)) fetchQR(sessions[0].key)

      if (sessions.length > 0 && qrKey) {
        GetSessionShortCode(qrKey).then((sc) => {
          if (!disposed) shortCode = sc ?? null
        }).catch(() => {})
      }

      if (sessions.length > 0) {
        ListTextMessages(sessions[0].key).then(msgs => {
          const incoming = msgs ?? []
          if (!textMessagesInitialized) {
            incoming.forEach(m => { if (m?.id) knownTextMessageIds.add(m.id) })
            textMessagesInitialized = true
          } else {
            let hasNewPhoneLink = false
            let hasNewPhoneMessage = false
            for (const m of incoming) {
              if (m?.id && !knownTextMessageIds.has(m.id)) {
                knownTextMessageIds.add(m.id)
                if (m.sender === 'phone') {
                  if (m.isLink) hasNewPhoneLink = true
                  else hasNewPhoneMessage = true
                }
              }
            }
            if (hasNewPhoneLink) {
              showToast('Received web link from phone', 'info')
              liveAnnouncement = 'Received web link from phone'
            } else if (hasNewPhoneMessage) {
              showToast('Received note from phone', 'info')
              liveAnnouncement = 'Received note from phone'
            }
          }
          textMessages = incoming
        }).catch(() => {})
      } else {
        textMessages = []
        knownTextMessageIds.clear()
        textMessagesInitialized = false
      }
    },
    (err) => { errorText = stringOfError(err) },
    () => disposed
  )

  async function fetchQR(key: string): Promise<void> {
    if (!key) return
    qrKey = key
    try {
      const data = (qrUseHttps && localHttpsStatus?.active)
        ? await SessionHTTPSQR(key, false)
        : await SessionQR(key)
      if (qrKey === key) { qrUrl = data; qrError = '' }
    } catch (err) {
      if (qrKey === key) { qrUrl = ''; qrError = stringOfError(err) }
    }
  }

  function toggleQrHttpsAction(useHttps: boolean): void {
    qrUseHttps = useHttps
    if (qrKey) {
      void fetchQR(qrKey)
    }
  }

  function handleNetworkStateUpdate(st: netenv.NetworkState): void {
    if (!st) return
    networkState = st
    const next = st.interfaces ?? []
    interfaces = next

    if (st.status === 'no_network') {
      ifaceError = st.error || 'No network connection available'
      selectedIp = ''
      if (sessions.length > 0) {
        serverAddress = ''
      }
    } else if (st.status === 'error') {
      ifaceError = st.error || 'Network detection failed'
    } else {
      ifaceError = ''
      if (next.length === 1) {
        selectedIp = next[0].ip
      } else if (settingsState.preferredInterface && next.some((item) => item.name === settingsState.preferredInterface)) {
        const prefMatch = next.find((item) => item.name === settingsState.preferredInterface && (item.family === 'IPv4' || !item.family)) ?? next.find((item) => item.name === settingsState.preferredInterface)
        if (prefMatch) {
          selectedIp = prefMatch.ip
        }
      } else if (st.ip && (!selectedIp || !next.some((item) => item.ip === selectedIp))) {
        selectedIp = st.ip
      }

      if (st.serverAddress) {
        serverAddress = st.serverAddress
        if (sessions.length > 0 && qrKey) {
          fetchQR(qrKey)
        }
      }
    }
  }

  async function refreshNetwork(): Promise<void> {
    if (refreshingNetwork) return
    const generation = ++networkRefreshGeneration
    loadingIfaces = true
    refreshingNetwork = true
    ifaceError = ''
    try {
      const fresh = await RefreshNetwork()
      if (generation !== networkRefreshGeneration) return
      handleNetworkStateUpdate(fresh)
    } catch (err) {
      if (generation !== networkRefreshGeneration) return
      ifaceError = stringOfError(err)
    } finally {
      if (generation === networkRefreshGeneration) {
        loadingIfaces = false
        refreshingNetwork = false
      }
    }
  }

  async function startSession(): Promise<void> {
    if (starting) return
    if (interfaces.length > 1 && !selectedIp) {
      errorText = 'Choose the network interface that connects to the phone, then start.'
      return
    }
    starting = true
    try {
      await refreshNetwork()
      if (ifaceError) throw new Error(ifaceError)
      if (interfaces.length === 0) throw new Error('No network available. Connect to Wi-Fi or Ethernet to continue.')
      if (interfaces.length > 1 && !selectedIp) {
        throw new Error('Choose the network interface that connects to the phone, then start.')
      }
      const pinClean = sessionPinCode.trim()
      const hasPolicy = Boolean(pinClean) || sessionMaxDownloads > 0 || sessionDurationMinutes > 0
      const v = hasPolicy
        ? await StartSessionWithConfig({
            ip: selectedIp,
            pinCode: pinClean,
            maxDownloads: sessionMaxDownloads,
            durationMinutes: sessionDurationMinutes,
            oneTimeAutoEnd: sessionMaxDownloads === 1
          } as any)
        : await StartSession(selectedIp)
      activeInterfaceName = v.interfaceName ?? ''; activeAddress = v.address ?? ''
      await fetchQR(v.key)
      liveAnnouncement = tFn('announcements.sessionStarted')
      refresh()
    } catch (err) {
      report(err)
    } finally {
      starting = false
    }
  }

  function endSession(key: string): void {
    const k = `end:${key}`; if (isBusy(k)) return
    setBusy(k, true)
    EndSession(key).then(() => {
      liveAnnouncement = tFn('announcements.sessionEnded')
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function decide(u: main.UploadView, approve: boolean): void {
    const k = `${approve ? 'approve' : 'reject'}:${u.id}`; if (isBusy(k)) return
    setBusy(k, true)
    const call = approve ? ApproveUpload(u.id) : RejectUpload(u.id)
    call.then(() => {
      liveAnnouncement = approve ? tFn('announcements.uploadApproved', { name: u.name || 'file' }) : tFn('announcements.uploadRejected', { name: u.name || 'file' })
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function decideBatch(batch: main.BatchView, approve: boolean): void {
    const k = `${approve ? 'approve' : 'reject'}-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    const call = approve ? ApproveBatch(batch.id) : RejectBatch(batch.id)
    call.then(() => {
      liveAnnouncement = approve ? tFn('announcements.batchApproved', { name: batch.rootName || 'batch' }) : tFn('announcements.batchRejected', { name: batch.rootName || 'batch' })
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function decideBatchWithPolicy(batch: main.BatchView, policy: string): void {
    const k = `approve-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    ApproveBatchWithPolicy(batch.id, policy).then(() => {
      liveAnnouncement = tFn('announcements.batchApproved', { name: batch.rootName || 'batch' })
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function cancelBatch(batch: main.BatchView): void {
    const k = `cancel-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    CancelBatch(batch.id).then(() => {
      liveAnnouncement = tFn('announcements.batchCanceled', { name: batch.rootName || 'batch' })
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function cancelUpload(id: string): void {
    const k = `cancel:${id}`; if (isBusy(k)) return
    setBusy(k, true)
    CancelUpload(id).then(() => {
      liveAnnouncement = tFn('announcements.uploadCanceled')
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function pauseBatch(batch: main.BatchView): void {
    const k = `pause-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    PauseBatch(batch.id).then(() => {
      liveAnnouncement = 'Transfer paused'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function toggleQueuePaused(): void {
    const k = 'queue-toggle'; if (isBusy(k)) return
    setBusy(k, true)
    const action = queuePaused ? ResumeQueue() : PauseQueue()
    action.then(() => {
      queuePaused = !queuePaused
      liveAnnouncement = queuePaused ? 'Queue paused' : 'Queue resumed'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function pauseBatchItem(batchId: string, itemId: string): void {
    const k = `pause-item:${batchId}:${itemId}`; if (isBusy(k)) return
    setBusy(k, true)
    PauseBatchItem(batchId, itemId).then(() => refresh()).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function resumeBatchItem(batchId: string, itemId: string): void {
    const k = `resume-item:${batchId}:${itemId}`; if (isBusy(k)) return
    setBusy(k, true)
    ResumeBatchItem(batchId, itemId).then(() => refresh()).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function prioritizeBatchItem(batchId: string, itemId: string): void {
    const k = `prio-item:${batchId}:${itemId}`; if (isBusy(k)) return
    setBusy(k, true)
    PrioritizeBatchItemNext(batchId, itemId).then(() => {
      liveAnnouncement = 'File moved to front of queue'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function prioritizeBatch(batch: main.BatchView): void {
    const k = `prio-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    PrioritizeBatchNext(batch.id).then(() => {
      liveAnnouncement = 'Batch prioritized next'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function reorderBatchItems(batchId: string, itemIds: string[]): void {
    const k = `reorder-batch:${batchId}`; if (isBusy(k)) return
    setBusy(k, true)
    ReorderBatchItems(batchId, itemIds).then(() => refresh()).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function resumeBatch(batch: main.BatchView): void {
    const k = `resume-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    ResumeBatch(batch.id).then(() => {
      liveAnnouncement = 'Transfer ready to resume'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function discardBatch(batch: main.BatchView): void {
    const k = `discard-batch:${batch.id}`; if (isBusy(k)) return
    setBusy(k, true)
    DiscardBatch(batch.id).then(() => {
      liveAnnouncement = 'Partial upload discarded'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function discardUpload(id: string): void {
    const k = `discard-upload:${id}`; if (isBusy(k)) return
    setBusy(k, true)
    DiscardUpload(id).then(() => {
      liveAnnouncement = 'Partial upload discarded'
      refresh()
    }).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function pickFiles(): void {
    if (picking) return
    picking = true; PickFilesForSharing().then(refresh).catch(report).finally(() => { picking = false })
  }

  function pickFolder(): void {
    if (pickingFolder) return
    pickingFolder = true
    PickFolderForSharing().then(refresh).catch(report).finally(() => { pickingFolder = false })
  }

  function revokeSource(id: string): void {
    const k = `revoke-source:${id}`; if (isBusy(k)) return
    setBusy(k, true); RevokeSharedSource(id).then(refresh).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  function handleDrop(_x: number, _y: number, paths: string[]): void {
    if (!paths.length) return
    if (activeTab === 'computers') {
      const merged = new Set([...peerStagedPaths, ...paths])
      peerStagedPaths = Array.from(merged)
      showToast(`Staged ${paths.length} item(s) for Computer Sharing`, 'info')
      return
    }
    AddDroppedSources(paths).then(() => {
      liveAnnouncement = tFn('announcements.itemsAdded', { count: paths.length })
      refresh()
    }).catch(report)
  }

  function revoke(id: string): void {
    const k = `revoke:${id}`; if (isBusy(k)) return
    setBusy(k, true); RevokeSharedFile(id).then(refresh).catch((e) => report(e, k)).finally(() => setBusy(k, false))
  }

  async function clearAllShared(): Promise<void> {
    const revokes: Promise<any>[] = []
    for (const f of files) {
      revokes.push(RevokeSharedFile(f.id))
    }
    for (const s of sources) {
      revokes.push(RevokeSharedSource(s.id))
    }
    try {
      await Promise.all(revokes)
      showToast('Cleared all shared items', 'info')
      refresh()
    } catch (e) {
      report(e)
    }
  }

  // Quick Text actions
  async function toggleClipboardSyncAction(): Promise<void> {
    try {
      const next = !(clipboardStatus?.enabled ?? false)
      clipboardStatus = await SetClipboardSyncEnabled(next)
      if (settingsState) {
        settingsState = { ...settingsState, autoClipboardSync: next } as main.SettingsView
      }
      showToast(next ? 'Auto-Clipboard Sync enabled for trusted devices' : 'Auto-Clipboard Sync disabled', 'info')
    } catch (err) {
      report(err)
    }
  }

  async function toggleClipboardPauseAction(): Promise<void> {
    try {
      const nextPause = !(clipboardStatus?.paused ?? false)
      clipboardStatus = await SetClipboardSyncPaused(nextPause)
      showToast(nextPause ? 'Clipboard Sync paused' : 'Clipboard Sync resumed', 'info')
    } catch (err) {
      report(err)
    }
  }

  async function sendTextAction(): Promise<void> {
    if (!textInput.trim() || sendingText || !sessions.length) return
    sendingText = true
    const toSend = textInput.trim()
    try {
      const sent = await SendTextMessage(sessions[0].key, toSend)
      textInput = ''
      if (sent && sent.id) {
        knownTextMessageIds.add(sent.id)
        textMessages = [...textMessages, sent]
      }
      refresh()
    } catch (err) {
      report(err)
    } finally {
      sendingText = false
    }
  }

  async function clearTextAction(): Promise<void> {
    if (!sessions.length) return
    try {
      await ClearTextMessages(sessions[0].key)
      textMessages = []
      knownTextMessageIds.clear()
      showToast('Notes cleared', 'info')
      refresh()
    } catch (err) {
      report(err)
    }
  }

  function copyTextToClipboard(text: string): void {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(() => {
        fallbackCopyText(text)
      })
      return
    }
    fallbackCopyText(text)
  }

  function fallbackCopyText(text: string): void {
    try {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.focus()
      ta.select()
      document.execCommand('copy')
      document.body.removeChild(ta)
    } catch {
      // ignore
    }
  }

  // Connection Doctor actions
  async function openDoctor(): Promise<void> {
    doctorOpen = true
    await runDoctor()
  }

  async function runDoctor(): Promise<void> {
    doctorLoading = true
    doctorError = ''
    try {
      doctorReport = await RunConnectionDiagnostics()
    } catch (err) {
      doctorError = stringOfError(err)
    } finally {
      doctorLoading = false
    }
  }

  async function regenerateQRAction(): Promise<void> {
    if (sessions.length > 0 && qrKey) {
      await fetchQR(qrKey)
    }
  }

  // Guest Drop Box actions
  async function chooseGuestDestination(): Promise<void> {
    try {
      const picked = await PickGuestDestination()
      if (picked) guestDestDir = picked
    } catch (err) {
      report(err)
    }
  }

  async function loadPresets(): Promise<void> {
    try {
      presets = await ListGuestPresets()
      if (presets && presets.length > 0 && !selectedPresetId) {
        applyPreset(presets[0])
      }
    } catch (err) {
      console.error('Failed to load presets:', err)
    }
  }

  function applyPreset(p: guest.Preset) {
    selectedPresetId = p.id
    guestTitle = p.title || p.name
    guestDescription = p.description || ''
    guestDurationMinutes = p.durationMinutes || 60
    guestCollisionPolicy = (p.collisionPolicy as 'preserve_both' | 'reject') || 'preserve_both'
    guestFormSchema = p.formSchema || []
  }

  async function pickGuestShareAction(selectFolder: boolean): Promise<void> {
    try {
      const picked = await PickGuestSharePaths(selectFolder)
      if (!picked || picked.length === 0) return
      const isLive = Boolean(guestRoomState?.room && guestRoomState.room.state !== 'ended' && guestRoomState.room.state !== 'expired')
      if (isLive) {
        await AddGuestSharedPaths(picked)
        showToast(selectFolder ? 'Shared folder added to room' : `Shared ${picked.length} file(s) with guests`, 'success')
        refresh()
      } else {
        const merged = new Set([...guestSharedPaths, ...picked])
        guestSharedPaths = Array.from(merged)
      }
    } catch (err) {
      report(err)
    }
  }

  function removeStagedGuestSharePath(index: number): void {
    guestSharedPaths = guestSharedPaths.filter((_, i) => i !== index)
  }

  async function removeGuestSharedSourceAction(sourceId: string): Promise<void> {
    try {
      await RemoveGuestSharedSource(sourceId)
      showToast('Removed shared item from room', 'info')
      refresh()
    } catch (err) {
      report(err)
    }
  }

  async function startGuestRoomAction(): Promise<void> {
    if (guestStarting) return
    guestStarting = true
    try {
      await StartGuestRoomWithConfig({
        destinationDir: guestDestDir,
        durationMinutes: guestDurationMinutes,
        mode: guestMode,
        autoApproveGuests: guestAutoApproveGuests,
        pinCode: guestPinCode.trim(),
        maxDownloads: guestMode === 'upload_only' ? 0 : guestMaxDownloads,
        sharedPaths: guestMode === 'upload_only' ? [] : guestSharedPaths,
        title: guestTitle,
        description: guestDescription,
        collisionPolicy: guestCollisionPolicy,
        formSchema: guestFormSchema,
        expectedParticipants: []
      } as any)
      refresh()
    } catch (err) {
      report(err)
    } finally {
      guestStarting = false
    }
  }

  async function exportCollectionAction(_roomId?: string): Promise<void> {
    if (exporting) return
    try {
      const targetPath = await PickExportDestination()
      if (!targetPath) return
      exporting = true
      exportSuccessMsg = ''
      const res = await ExportGuestCollection(targetPath)
      exportSuccessMsg = `Exported ${res.totalFiles} files (${formatBytes(res.totalBytes)})`
      setTimeout(() => { exportSuccessMsg = '' }, 5000)
    } catch (err) {
      report(err)
    } finally {
      exporting = false
    }
  }

  async function loadTemplates(): Promise<void> {
    loadingTemplates = true
    try {
      templates = await ListGuestTemplates()
    } catch (err) {
      report(err)
    } finally {
      loadingTemplates = false
    }
  }

  async function startFromTemplateAction(tplId: string): Promise<void> {
    try {
      await StartGuestRoomFromTemplate(tplId, guestDestDir)
      activeTab = 'guest'
      showToast('Started room from template', 'success')
      refresh()
    } catch (err) {
      report(err)
    }
  }

  async function duplicateTemplateAction(tplId: string): Promise<void> {
    const match = templates.find(t => t.id === tplId)
    const currentName = match?.name || 'Template'
    const newName = prompt('Enter a name for the duplicated template:', `${currentName} (Copy)`)
    if (!newName) return
    try {
      await DuplicateGuestTemplate(tplId, newName)
      showToast('Template duplicated', 'success')
      await loadTemplates()
    } catch (err) {
      report(err)
    }
  }

  async function deleteTemplateAction(tplId: string): Promise<void> {
    try {
      await DeleteGuestTemplate(tplId)
      showToast('Template deleted', 'info')
      await loadTemplates()
    } catch (err) {
      report(err)
    }
  }

  async function loadAuditLogs(): Promise<void> {
    auditLoading = true
    try {
      const filter: any = { limit: 100, offset: 0 }
      if (auditFilterType) filter.eventType = auditFilterType
      if (auditFilterOutcome) filter.outcome = auditFilterOutcome
      const res = await ListAuditEvents(filter)
      auditEntries = res.entries || []
      auditTotal = res.total || 0
    } catch (err) {
      report(err)
    } finally {
      auditLoading = false
    }
  }

  async function clearAuditAction(): Promise<void> {
    try {
      await ClearAuditHistory()
      showToast('Audit history cleared', 'info')
      await loadAuditLogs()
    } catch (err) {
      report(err)
    }
  }

  async function loadTrustedDevices(): Promise<void> {
    loadingDevices = true
    try {
      const [res, pStatus] = await Promise.all([
        ListTrustedDevices(),
        GetPairingStatus()
      ])
      trustedDevices = res ?? []
      pairingStatus = pStatus ?? null
    } catch (err) {
      report(err)
    } finally {
      loadingDevices = false
    }
  }

  async function handleApprovePairing(clientIP: string): Promise<void> {
    if (!clientIP || pairingActionLoading) return
    pairingActionLoading = true
    try {
      await ApprovePairing(clientIP)
      pairingStatus = await GetPairingStatus()
      if (activeTab === 'devices') {
        await loadTrustedDevices()
      }
      showToast('Pairing request approved', 'success')
    } catch (err) {
      report(err)
    } finally {
      pairingActionLoading = false
    }
  }

  async function handleDenyPairing(clientIP: string): Promise<void> {
    if (!clientIP || pairingActionLoading) return
    pairingActionLoading = true
    try {
      await DenyPairing(clientIP)
      pairingStatus = await GetPairingStatus()
      showToast('Pairing request denied', 'info')
    } catch (err) {
      report(err)
    } finally {
      pairingActionLoading = false
    }
  }

  async function handleReArmPairing(): Promise<void> {
    if (rearmingLoading) return
    rearmingLoading = true
    try {
      await ReArmPairing()
      pairingStatus = await GetPairingStatus()
      showToast('Pairing re-armed successfully', 'success')
    } catch (err) {
      report(err)
    } finally {
      rearmingLoading = false
    }
  }

  async function toggleDeviceAutoApprove(id: string, currentVal: boolean): Promise<void> {
    try {
      await SetDeviceAutoApprove(id, !currentVal)
      await loadTrustedDevices()
      showToast(currentVal ? 'Auto-approve disabled' : 'Auto-approve enabled', 'info')
    } catch (err) {
      report(err)
    }
  }

  async function updateDevicePolicyAction(id: string, policy: devices.DevicePolicy): Promise<void> {
    try {
      await SetDevicePolicy(id, policy)
      await loadTrustedDevices()
      showToast('Updated device acceptance policy', 'success')
    } catch (err) {
      report(err)
    }
  }

  async function setVisibilityModeAction(mode: string): Promise<void> {
    try {
      visibilityState = await SetVisibilityMode(mode)
      showToast(
        mode === 'hidden'
          ? 'Visibility set to Hidden (QR sharing stays independent)'
          : mode === 'trusted'
            ? 'Visibility set to Trusted Devices Only'
            : mode === 'temporary_everyone'
              ? 'Visible to Everyone for 10 minutes'
              : 'Visible to Everyone',
        'info'
      )
    } catch (err) {
      report(err)
    }
  }

  async function setQRSharingPausedAction(paused: boolean): Promise<void> {
    try {
      visibilityState = await SetQRSharingPaused(paused)
      showToast(paused ? 'QR sharing paused' : 'QR sharing resumed', 'info')
    } catch (err) {
      report(err)
    }
  }

  async function revokeAllSessionsAction(): Promise<void> {
    try {
      await RevokeAllSessions()
      refresh()
      showToast('Revoked all active sessions', 'info')
    } catch (err) {
      report(err)
    }
  }

  async function regenerateShortCodeAction(key: string): Promise<void> {
    if (!key) return
    try {
      shortCode = await RegenerateSessionShortCode(key)
      showToast('Generated new 6-digit connection code', 'success')
    } catch (err) {
      report(err)
    }
  }

  async function ensurePeerServerAction(): Promise<void> {
    try {
      await EnsurePeerServer()
      refresh()
    } catch {
      // Non-fatal if network interface is unavailable yet
    }
  }

  async function ensurePeerShortCodeAction(): Promise<void> {
    try {
      shortCode = await EnsurePeerSessionShortCode()
      refresh()
    } catch (err) {
      report(err)
    }
  }

  async function triggerPeerScanAction(): Promise<void> {
    scanningPeers = true
    try {
      nearbyPeers = (await TriggerNearbyScan()) ?? []
    } catch (err) {
      report(err)
    } finally {
      scanningPeers = false
    }
  }

  async function pickPeerFilesAction(): Promise<void> {
    try {
      const picked = await PickFilesForPeer()
      if (picked && picked.length) {
        const merged = new Set([...peerStagedPaths, ...picked])
        peerStagedPaths = Array.from(merged)
      }
    } catch (err) {
      report(err)
    }
  }

  async function pickPeerFolderAction(): Promise<void> {
    try {
      const picked = await PickFolderForPeer()
      if (picked) {
        peerStagedPaths = [picked]
      }
    } catch (err) {
      report(err)
    }
  }

  async function sendToPeerAction(req: main.PeerSendRequest): Promise<void> {
    sendingToPeer = true
    try {
      const job = await ConnectAndSendToPeer(req)
      peerTransfers = [job, ...peerTransfers.filter((j) => j.id !== job.id)]
      peerStagedPaths = []
      showToast(`Sending to ${job.peerName}…`, 'info')
    } catch (err) {
      report(err)
    } finally {
      sendingToPeer = false
    }
  }

  async function pairWithPeerAction(req: main.PeerPairRequest): Promise<void> {
    try {
      const res = await PairWithPeer(req)
      await loadTrustedDevices()
      showToast(`Paired with ${req.peerName || res.hostId}`, 'success')
    } catch (err) {
      report(err)
    } finally {
      pairingSasPrompt = null
    }
  }

  async function inspectPeerTargetAction(address: string, port: number): Promise<client.PeerProbeInfo | null> {
    return await InspectPeerTarget(address, port)
  }

  async function cancelPeerTransferAction(jobId: string): Promise<void> {
    try {
      await CancelPeerTransfer(jobId)
      refresh()
    } catch (err) {
      report(err)
    }
  }

  async function clearCompletedPeerTransfersAction(): Promise<void> {
    await ClearCompletedPeerTransfers()
    refresh()
  }

  async function resolvePairSasAction(requestId: string, approved: boolean): Promise<void> {
    pairingSasPrompt = null
    await ResolvePeerPairingSAS(requestId, approved)
  }

  async function removeDeviceAction(id: string): Promise<void> {
    try {
      await RemoveTrustedDevice(id)
      await loadTrustedDevices()
      showToast('Device removed from trusted list', 'info')
    } catch (err) {
      report(err)
    }
  }

  function pageTitle(tab: string): string {
    switch (tab) {
      case 'personal': return tFn('nav.personal')
      case 'computers': return tFn('nav.computers')
      case 'guest': return tFn('nav.guest')
      case 'templates': return tFn('nav.templates')
      case 'devices': return tFn('nav.devices')
      case 'history': return tFn('nav.history')
      case 'audit': return tFn('nav.audit')
      case 'settings': return tFn('nav.settings')
      default: return tFn('app.title')
    }
  }

  function pageDescription(tab: string): string {
    switch (tab) {
      case 'personal': return tFn('header.personalDesc')
      case 'computers': return tFn('header.computersDesc')
      case 'guest': return tFn('header.guestDesc')
      case 'templates': return tFn('header.templatesDesc')
      case 'devices': return tFn('header.devicesDesc')
      case 'history': return tFn('header.historyDesc')
      case 'audit': return tFn('header.auditDesc')
      case 'settings': return tFn('header.settingsDesc')
      default: return tFn('app.tagline')
    }
  }

  function toggleThemeQuick(): void {
    const current = document.documentElement.getAttribute('data-theme')
    const nextTheme = current === 'dark' ? 'light' : 'dark'
    settingsState.theme = nextTheme
    applyTheme(nextTheme)
    SaveSettings(settingsState).catch(() => {})
  }

  async function loadSettings(): Promise<void> {
    const urlTheme = typeof window !== 'undefined' ? new URLSearchParams(window.location.search).get('theme') : null
    try {
      const s = await GetSettings()
      settingsState = s
      applyTheme(urlTheme || s.theme)
      if (s.locale) setLocale(s.locale)
      if (s.preferredInterface && interfaces.length > 0 && !selectedIp) {
        const match = interfaces.find((item) => item.name === s.preferredInterface && (item.family === 'IPv4' || !item.family)) ?? interfaces.find((item) => item.name === s.preferredInterface)
        if (match) selectedIp = match.ip
      }
    } catch (err) {
      if (urlTheme) applyTheme(urlTheme)
      settingsError = stringOfError(err)
    }
  }

  async function handleSelectDownloadDir(): Promise<void> {
    try {
      const selected = await SelectDownloadDirectory()
      if (selected) {
        settingsState.downloadDir = selected
        settingsState.effectiveDir = selected
      }
    } catch (err) {
      settingsError = stringOfError(err)
    }
  }

  async function handleOpenDownloadFolder(): Promise<void> {
    try {
      await OpenDownloadFolder()
    } catch (err) {
      settingsError = stringOfError(err)
    }
  }

  async function refreshStorageStatus(): Promise<void> {
    try {
      storageStatus = await GetStorageStatus()
    } catch {
      // non-fatal background refresh
    }
  }

  async function handleSaveSettings(): Promise<void> {
    savingSettings = true
    settingsSavedAlert = ''
    settingsError = ''
    try {
      await SaveSettings(settingsState)
      applyTheme(settingsState.theme)
      if (settingsState.locale) setLocale(settingsState.locale)
      const reloaded = await GetSettings()
      settingsState = reloaded
      receiveDir = reloaded.effectiveDir
      await refreshStorageStatus()
      settingsSavedAlert = 'Settings saved successfully.'
      setTimeout(() => { settingsSavedAlert = '' }, 3000)
    } catch (err) {
      settingsError = stringOfError(err)
    } finally {
      savingSettings = false
    }
  }

  async function handleResetSettings(): Promise<void> {
    settingsSavedAlert = ''
    settingsError = ''
    try {
      const defaults = await ResetSettings()
      settingsState = defaults
      applyTheme(defaults.theme)
      setLocale(defaults.locale || 'system')
      receiveDir = defaults.effectiveDir
      await refreshStorageStatus()
      settingsSavedAlert = 'Settings restored to defaults.'
      setTimeout(() => { settingsSavedAlert = '' }, 3000)
    } catch (err) {
      settingsError = stringOfError(err)
    }
  }

  async function endGuestRoomAction(_id?: string): Promise<void> {
    const k = 'end-guest-room'
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await EndGuestRoom()
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function approveGuestAction(id: string): Promise<void> {
    const k = `approve-guest:${id}`
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await ApproveGuest(id)
      liveAnnouncement = tFn('announcements.guestApproved')
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function rejectGuestAction(id: string): Promise<void> {
    const k = `reject-guest:${id}`
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await RejectGuest(id)
      liveAnnouncement = tFn('announcements.guestRejected')
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function revokeGuestAction(id: string): Promise<void> {
    const k = `revoke-guest:${id}`
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await RevokeGuest(id)
      liveAnnouncement = tFn('announcements.guestRevoked')
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function approveGuestUploadAction(id: string): Promise<void> {
    const k = `approve-guest-upload:${id}`
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await ApproveGuestUpload(id)
      liveAnnouncement = tFn('announcements.guestUploadApproved')
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function rejectGuestUploadAction(id: string): Promise<void> {
    const k = `reject-guest-upload:${id}`
    if (isBusy(k)) return
    setBusy(k, true)
    try {
      await RejectGuestUpload(id)
      liveAnnouncement = tFn('announcements.guestUploadRejected')
      refresh()
    } catch (err) {
      report(err, k)
    } finally {
      setBusy(k, false)
    }
  }

  async function openGuestFolderAction(): Promise<void> {
    try {
      await OpenGuestFolder()
    } catch (err) {
      report(err)
    }
  }

  function copyGuestLink(url: string | undefined): void {
    if (!url) return
    copyTextToClipboard(url)
    guestCopiedLink = true
    setTimeout(() => { guestCopiedLink = false }, 2000)
  }

  $: currentNetwork = interfaces.length === 1
    ? interfaces[0]
    : interfaces.find((item) => item.ip === selectedIp) ?? (interfaces[0] || null)

  $: guestPendingCount = (guestRoomState?.pendingGuests?.length ?? 0) + (guestRoomState?.pendingUploads?.length ?? 0)

  onMount(() => {
    loadSettings()
    refresh()
    refreshNetwork()
    loadPresets()
    loadTemplates()
    EventsOn('network:changed', (st: netenv.NetworkState) => {
      handleNetworkStateUpdate(st)
    })
    EventsOn('visibility:changed', (st: devices.VisibilityState) => {
      visibilityState = st
    })
    EventsOn('discovery:peers', (peersList: discovery.Peer[]) => {
      if (!disposed) nearbyPeers = peersList ?? []
    })
    EventsOn('peer-transfer:updated', (job: main.PeerTransferJob) => {
      if (!disposed && job) {
        const idx = peerTransfers.findIndex((x) => x.id === job.id)
        if (idx >= 0) {
          peerTransfers = [...peerTransfers.slice(0, idx), job, ...peerTransfers.slice(idx + 1)]
        } else {
          peerTransfers = [job, ...peerTransfers]
        }
      }
    })
    EventsOn('peer-pair:sas', (prompt: main.PeerPairSASPrompt) => {
      if (!disposed) pairingSasPrompt = prompt
    })
    EventsOn('shares:added', (ev: { count?: number; names?: string[]; focusTab?: string }) => {
      if (!disposed && ev?.count && ev.count > 0) {
        if (ev.focusTab === 'personal') {
          activeTab = 'personal'
        }
        const firstName = ev.names && ev.names.length > 0 ? ev.names[0] : ''
        const msg = ev.count === 1
          ? (firstName ? `Ready to share "${firstName}"` : 'Added 1 item from File Manager to Share queue')
          : `Ready to share ${ev.count} items from File Manager`
        showToast(msg, 'success')
        refresh()
      }
    })
    GetAppVersion().then((v) => {
      appVersionInfo = v
    }).catch(report)
    CheckForUpdates(false).then((res) => {
      if (res && res.updateAvailable) {
        updateAvailableBadge = true
        updateCheckResult = res
      }
    }).catch(() => {})
    const eventCoalescer = createDesktopEventCoalescer({
      progressIntervalMs: 200,
      onRefresh: () => {
        if (!disposed) refresh()
      }
    })
    EventsOn('flitnix:event', (ev: DesktopRealtimeEvent) => {
      if (disposed) return
      eventCoalescer.handleEvent(ev)
      if (ev?.type === 'history.updated') {
        historyRevision += 1
      }
      if (ev?.type === 'remote.sas.prompt' && ev?.payload) {
        remoteSasPrompt = ev.payload as { peerId: string; peerName: string; sasCode: string }
      }
      if (ev?.type === 'sync.folders.updated') {
        watchFoldersRevision += 1
      }
      if (ev?.type === 'device.ping_alert' && ev?.payload && !pingMuted) {
        const p = ev.payload as { senderName?: string; message?: string }
        incomingPingAlert = {
          senderName: p.senderName || 'Connected Device',
          message: p.message || 'Find My Device ping received'
        }
        showToast(incomingPingAlert.message, 'info')
      }
    })
    EventsOn('settings:changed', (s: main.SettingsView) => {
      if (!disposed && s) settingsState = s
    })
    EventsOn('flitnix:navigate', (dest: { tab?: TabName }) => {
      if (!disposed && dest?.tab && validTabs.includes(dest.tab)) {
        switchTab(dest.tab)
      }
    })
    const onVisibilityChange = () => {
      if (!disposed && typeof document !== 'undefined' && document.visibilityState === 'visible') {
        refresh()
      }
    }
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisibilityChange)
    }
    const reconcileId = setInterval(() => {
      if (disposed) return
      const hasActiveWork =
        sessions.length > 0 ||
        Boolean(guestRoomState?.room) ||
        peerTransfers.some((j) => j.state === 'sending' || j.state === 'receiving')
      if (hasActiveWork) {
        refresh()
      }
    }, 15000)
    OnFileDrop(handleDrop, true)
    return () => {
      disposed = true
      clearInterval(reconcileId)
      eventCoalescer.dispose()
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVisibilityChange)
      }
      OnFileDropOff()
      EventsOff('flitnix:event')
      EventsOff('settings:changed')
      EventsOff('flitnix:navigate')
      EventsOff('network:changed')
      EventsOff('visibility:changed')
      EventsOff('discovery:peers')
      EventsOff('peer-transfer:updated')
      EventsOff('peer-pair:sas')
    }
  })
</script>

{#if compactState.active}
  <div class="compact-drop-shell" style="display:flex; flex-direction:column; justify-content:space-between; height:100vh; padding: var(--space-sm); box-sizing:border-box; background:var(--bg-app); color:var(--text-primary); gap: var(--space-xs);">
    <div style="display:flex; align-items:center; justify-content:space-between; gap: var(--space-xs);">
      <div style="display:flex; align-items:center; gap: var(--space-xs);">
        <img src={logoUrl} alt="Flitnix" style="width:24px; height:24px; border-radius: 0;" />
        <strong style="font-size:14px;">Flitnix Mini Drop</strong>
      </div>
      <button type="button" class="button secondary small" on:click={exitMiniDropMode} title="Restore full desktop window">
        Full Mode
      </button>
    </div>

    <div style="flex:1; border:2px dashed var(--accent); border-radius: 0; background:var(--bg-surface); display:flex; flex-direction:column; align-items:center; justify-content:center; text-align:center; padding: var(--space-sm); gap: var(--space-xs);">
      <div style="font-size:28px;">↓</div>
      <strong style="font-size:14px;">Drop files or folders here</strong>
      <span style="font-size:12px; color:var(--text-secondary);">
        {#if sessions.length > 0}
          {files.length + sources.length} item(s) shared, Session active
        {:else}
          Shared items ready when session starts
        {/if}
      </span>
      <div style="display:flex; gap: var(--space-xs); margin-top: var(--space-2xs); flex-wrap:wrap; justify-content:center;">
        <button type="button" class="button primary small" on:click={pickFiles} disabled={picking}>+ Files</button>
        <button type="button" class="button secondary small" on:click={pickFolder} disabled={pickingFolder}>+ Folder</button>
      </div>
    </div>

    <div style="display:flex; align-items:center; justify-content:space-between; gap: var(--space-xs); font-size:12px;">
      <label style="display:flex; align-items:center; gap: var(--space-2xs); cursor:pointer;" title="Supported on Windows, macOS, and X11; Wayland compositors may ignore always-on-top">
        <input type="checkbox" checked={compactState.alwaysOnTop} on:change={(e) => toggleCompactAlwaysOnTop((e.currentTarget as HTMLInputElement).checked)} />
        <span>Always on top</span>
      </label>
      {#if sessions.length > 0}
        <button type="button" class="button ghost small" on:click={() => pingDevicesAction('')}> Ping</button>
      {/if}
    </div>
  </div>
{:else}
<div class="app-shell">
  <!-- SIDEBAR -->
  <aside class="app-sidebar" aria-label={$t('nav.tabsLabel')}>
    <div class="sidebar-brand">
      <img class="brand-logo-img" src={logoUrl} alt="Flitnix" width="40" height="40" />
      <div class="brand-info">
        <h1>{$t('app.title')}</h1>
        <span class="brand-badge">LAN Transfer</span>
      </div>
    </div>

    <!-- Navigation Tab List -->
    <nav class="sidebar-nav-container" aria-label={$t('nav.tabsLabel')}>
      <div class="sidebar-nav" role="tablist" aria-label={$t('nav.tabsLabel')} aria-orientation="vertical" tabindex="-1" on:keydown={handleTabKeydown}>
        <!-- TRANSFER SECTION -->
        <div class="sidebar-section-title">{$t('sidebar.sectionTransfer')}</div>

        <button
          type="button"
          id="tab-personal"
          role="tab"
          aria-selected={activeTab === 'personal'}
          aria-controls="panel-personal"
          tabindex={activeTab === 'personal' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'personal'}
          on:click={() => switchTab('personal')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <polyline points="17 1 21 5 17 9"></polyline>
              <path d="M3 11V9a4 4 0 0 1 4-4h14"></path>
              <polyline points="7 23 3 19 7 15"></polyline>
              <path d="M21 13v2a4 4 0 0 1-4 4H3"></path>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.personal')}</span>
          {#if (pending.length + pendingBatches.length) > 0}
            <span class="tab-badge pulse-green">{pending.length + pendingBatches.length}</span>
          {:else if sessions.length > 0}
            <span class="tab-dot-online" title="Session active"></span>
          {/if}
        </button>

        <button
          type="button"
          id="tab-computers"
          role="tab"
          aria-selected={activeTab === 'computers'}
          aria-controls="panel-computers"
          tabindex={activeTab === 'computers' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'computers'}
          on:click={() => switchTab('computers')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="2" y="3" width="20" height="14" rx="2" ry="2"></rect>
              <line x1="8" y1="21" x2="16" y2="21"></line>
              <line x1="12" y1="17" x2="12" y2="21"></line>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.computers')}</span>
          {#if nearbyPeers.length > 0}
            <span class="tab-badge">{nearbyPeers.length}</span>
          {/if}
        </button>

        <button
          type="button"
          id="tab-guest"
          role="tab"
          aria-selected={activeTab === 'guest'}
          aria-controls="panel-guest"
          tabindex={activeTab === 'guest' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'guest'}
          on:click={() => switchTab('guest')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"></path>
              <polyline points="7 10 12 15 17 10"></polyline>
              <line x1="12" y1="15" x2="12" y2="3"></line>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.guest')}</span>
          {#if guestPendingCount > 0}
            <span class="tab-badge pulse-green">{guestPendingCount}</span>
          {:else if guestRoomState?.room && guestRoomState.room.state !== 'ended'}
            <span class="tab-badge warm">LIVE</span>
          {/if}
        </button>

        <button
          type="button"
          id="tab-templates"
          role="tab"
          aria-selected={activeTab === 'templates'}
          aria-controls="panel-templates"
          tabindex={activeTab === 'templates' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'templates'}
          on:click={() => switchTab('templates')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="3" y="3" width="18" height="18" rx="2" ry="2"></rect>
              <line x1="3" y1="9" x2="21" y2="9"></line>
              <line x1="9" y1="21" x2="9" y2="9"></line>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.templates')}</span>
          {#if templates.length > 0}
            <span class="tab-badge muted-count">{templates.length}</span>
          {/if}
        </button>

        <!-- MANAGEMENT SECTION -->
        <div class="sidebar-section-title">{$t('sidebar.sectionManagement')}</div>

        <button
          type="button"
          id="tab-devices"
          role="tab"
          aria-selected={activeTab === 'devices'}
          aria-controls="panel-devices"
          tabindex={activeTab === 'devices' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'devices'}
          on:click={() => switchTab('devices')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="2" y="3" width="20" height="14" rx="2" ry="2"></rect>
              <line x1="8" y1="21" x2="16" y2="21"></line>
              <line x1="12" y1="17" x2="12" y2="21"></line>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.devices')}</span>
          {#if pairingStatus?.requiresApproval}
            <span class="tab-badge alert-amber">1</span>
          {/if}
        </button>

        <button
          type="button"
          id="tab-history"
          role="tab"
          aria-selected={activeTab === 'history'}
          aria-controls="panel-history"
          tabindex={activeTab === 'history' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'history'}
          on:click={() => switchTab('history')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <circle cx="12" cy="12" r="10"></circle>
              <polyline points="12 6 12 12 16 14"></polyline>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.history')}</span>
        </button>

        <button
          type="button"
          id="tab-audit"
          role="tab"
          aria-selected={activeTab === 'audit'}
          aria-controls="panel-audit"
          tabindex={activeTab === 'audit' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'audit'}
          on:click={() => switchTab('audit')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"></path>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.audit')}</span>
        </button>

        <!-- SYSTEM SECTION -->
        <div class="sidebar-section-title">{$t('sidebar.sectionSystem')}</div>

        <button
          type="button"
          id="tab-settings"
          role="tab"
          aria-selected={activeTab === 'settings'}
          aria-controls="panel-settings"
          tabindex={activeTab === 'settings' ? 0 : -1}
          class="nav-tab-btn"
          class:active={activeTab === 'settings'}
          on:click={() => switchTab('settings')}
        >
          <span class="nav-tab-icon" aria-hidden="true">
            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <circle cx="12" cy="12" r="3"></circle>
              <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z"></path>
            </svg>
          </span>
          <span class="nav-tab-label">{$t('nav.settings')}</span>
        </button>
      </div>
    </nav>

    <!-- SIDEBAR FOOTER -->
    <div class="sidebar-footer">
      <button
        type="button"
        class="doctor-nav-btn"
        on:click={openDoctor}
        aria-label={$t('nav.doctorLabel', { status: doctorReport?.overallStatus || 'ready' })}
      >
        <div style="display: flex; align-items: center; gap: var(--space-xs);">
          <span class="status-indicator-dot" class:warn={doctorReport?.overallStatus === 'WARNING'} class:fail={doctorReport?.overallStatus === 'FAIL'}></span>
          <span>{$t('nav.doctor')}</span>
        </div>
        <span class="status-tag {doctorReport?.overallStatus?.toLowerCase() || 'ready'}">
          {doctorReport?.overallStatus || 'Ready'}
        </span>
      </button>

      <div class="sidebar-app-version">
        <span>Flitnix {appVersionInfo?.version ? `v${appVersionInfo.version}` : $t('sidebar.version')}</span>
        {#if updateAvailableBadge}
          <button
            type="button"
            class="update-pill-badge"
            on:click={() => { updateModalOpen = true }}
            title="Update available"
          >
            Update
          </button>
        {/if}
      </div>
    </div>
  </aside>

  <!-- MAIN VIEWPORT -->
  <div class="main-viewport">
    <header class="main-header">
      <div class="header-inner">
        <div class="header-title-area">
          <h2>{pageTitle(activeTab)}</h2>
          <p>{pageDescription(activeTab)}</p>
        </div>

        <div class="header-actions">
          {#if currentNetwork}
            <div class="network-header-pill" title="{currentNetwork.friendlyName || currentNetwork.name} ({currentNetwork.ip})">
              <span class="pulse-dot"></span>
              <span>{currentNetwork.friendlyName || currentNetwork.type || 'Connected'}</span>
            </div>
          {/if}

          <div class="status-pill" class:online={sessions.length > 0}>
            <span class="pulse-dot"></span>
            <span>{sessions.length > 0 ? $t('app.sessionActive') : $t('app.sessionInactive')}</span>
          </div>

          {#if sessions.length > 0}
            <button
              type="button"
              class="button ghost small"
              on:click={() => pingDevicesAction('')}
              title="Ring connected phone/devices (Find My Device)"
            >
               Ping
            </button>
          {/if}

          <button
            type="button"
            class="button ghost small"
            on:click={enterMiniDropMode}
            title="Switch to a floating Droplet"
          >
            Droplet
          </button>

          <button
            type="button"
            class="theme-toggle-header-btn"
            on:click={toggleThemeQuick}
            title={settingsState.theme === 'dark' ? 'Switch to Light Mode' : 'Switch to Dark Mode'}
            aria-label="Toggle light/dark theme"
          >
            {#if settingsState.theme === 'dark'}
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <circle cx="12" cy="12" r="5"></circle>
                <line x1="12" y1="1" x2="12" y2="3"></line>
                <line x1="12" y1="21" x2="12" y2="23"></line>
                <line x1="4.22" y1="4.22" x2="5.64" y2="5.64"></line>
                <line x1="18.36" y1="18.36" x2="19.78" y2="19.78"></line>
                <line x1="1" y1="12" x2="3" y2="12"></line>
                <line x1="21" y1="12" x2="23" y2="12"></line>
                <line x1="4.22" y1="19.78" x2="5.64" y2="18.36"></line>
                <line x1="18.36" y1="5.64" x2="19.78" y2="4.22"></line>
              </svg>
            {:else}
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"></path>
              </svg>
            {/if}
          </button>
        </div>
      </div>

      <div class="sr-only" role="status" aria-live="polite" aria-atomic="true">
        {liveAnnouncement}
      </div>
    </header>

    <div class="main-content-scroll">
      <div class="main-content-inner content-limit-wrap">
        {#if incomingPingAlert}
          <div class="alert info" role="status" style="display:flex; justify-content:space-between; align-items:center; gap: var(--space-xs);">
            <span> <strong>{incomingPingAlert.senderName}:</strong> {incomingPingAlert.message}</span>
            <div style="display:flex; gap: var(--space-2xs);">
              <button type="button" class="button ghost small" on:click={togglePingMuteAction}>Mute</button>
              <button type="button" class="alert-dismiss" on:click={() => incomingPingAlert = null} aria-label="Dismiss">×</button>
            </div>
          </div>
        {/if}
        {#if errorText}
          <div class="alert danger" role="alert">
            <span>{errorText}</span>
            <button type="button" class="alert-dismiss" on:click={() => errorText = ''} aria-label={$t('app.dismiss')}>×</button>
          </div>
        {/if}

        {#if activeTab === 'personal'}
          <div id="panel-personal" role="tabpanel" aria-labelledby="tab-personal" tabindex="0">
            <PersonalTransferView
              onMediaShared={refresh}
              {sessions}
              {pending}
              {pendingBatches}
              {batches}
              {uploads}
              {downloads}
              {files}
              {sources}
              {storageStatus}
              {interfaces}
              {networkState}
              {refreshingNetwork}
              onRefreshNetwork={refreshNetwork}
              {selectedIp}
              {serverAddress}
              {localHttpsStatus}
              {qrUseHttps}
              bind:sessionPinCode
              bind:sessionMaxDownloads
              bind:sessionDurationMinutes
              {toggleQrHttpsAction}
              {qrUrl}
              {qrError}
              {qrKey}
              {starting}
              {picking}
              {pickingFolder}
              {textMessages}
              bind:textInput
              {sendingText}
              {isBusy}
              {startSession}
              {endSession}
              {fetchQR}
              {pickFiles}
              {pickFolder}
              {revoke}
              {revokeSource}
              {clearAllShared}
              {decide}
              {decideBatch}
              {decideBatchWithPolicy}
              {cancelUpload}
              {cancelBatch}
              {pauseBatch}
              {resumeBatch}
              {discardBatch}
              {queuePaused}
              {toggleQueuePaused}
              {pauseBatchItem}
              {resumeBatchItem}
              {prioritizeBatchItem}
              {prioritizeBatch}
              {reorderBatchItems}
              {discardUpload}
              {sendTextAction}
              {clearTextAction}
              {copyTextToClipboard}
              {showToast}
              {handleOpenDownloadFolder}
              {visibilityState}
              {shortCode}
              {clipboardStatus}
              {toggleClipboardSyncAction}
              {toggleClipboardPauseAction}
              {setVisibilityModeAction}
              {setQRSharingPausedAction}
              {revokeAllSessionsAction}
              {regenerateShortCodeAction}
              goToHistory={() => switchTab('history')}
            />
          </div>
        {:else if activeTab === 'computers'}
          <div id="panel-computers" role="tabpanel" aria-labelledby="tab-computers" tabindex="0">
            <ComputerSharingView
              {localPeerInfo}
              {nearbyPeers}
              {peerTransfers}
              stagedPaths={peerStagedPaths}
              {visibilityState}
              {shortCode}
              {pending}
              {pendingBatches}
              {serverAddress}
              scanning={scanningPeers}
              sending={sendingToPeer}
              {pairingSasPrompt}
              ensurePeerServerAction={ensurePeerServerAction}
              {ensurePeerShortCodeAction}
              {regenerateShortCodeAction}
              triggerScanAction={triggerPeerScanAction}
              {setVisibilityModeAction}
              pickFilesAction={pickPeerFilesAction}
              pickFolderAction={pickPeerFolderAction}
              clearStagedAction={() => { peerStagedPaths = [] }}
              {sendToPeerAction}
              {pairWithPeerAction}
              {inspectPeerTargetAction}
              {cancelPeerTransferAction}
              clearCompletedAction={clearCompletedPeerTransfersAction}
              {resolvePairSasAction}
              {decide}
              {decideBatch}
              {handleOpenDownloadFolder}
              {isBusy}
            />
          </div>
        {:else if activeTab === 'guest'}
          <div id="panel-guest" role="tabpanel" aria-labelledby="tab-guest" tabindex="0">
            <GuestDropBoxView
              {guestRoomState}
              {presets}
              bind:selectedPresetId
              bind:guestTitle
              bind:guestDescription
              bind:guestCollisionPolicy
              bind:guestFormSchema
              bind:guestDestDir
              bind:guestDurationMinutes
              bind:guestMode
              bind:guestAutoApproveGuests
              bind:guestPinCode
              bind:guestMaxDownloads
              {guestSharedPaths}
              {guestStarting}
              {guestCopiedLink}
              {exporting}
              {exportSuccessMsg}
              startRoom={startGuestRoomAction}
              endRoom={endGuestRoomAction}
              approveGuest={approveGuestAction}
              rejectGuest={rejectGuestAction}
              revokeGuest={revokeGuestAction}
              approveUpload={approveGuestUploadAction}
              rejectUpload={rejectGuestUploadAction}
              pickDestination={chooseGuestDestination}
              openFolder={openGuestFolderAction}
              pickShareFiles={() => pickGuestShareAction(false)}
              pickShareFolder={() => pickGuestShareAction(true)}
              removeStagedSharePath={removeStagedGuestSharePath}
              removeSharedSource={removeGuestSharedSourceAction}
              exportCollection={exportCollectionAction}
              copyGuestLink={copyGuestLink}
              {copyTextToClipboard}
              {showToast}
            />
          </div>
        {:else if activeTab === 'templates'}
          <div id="panel-templates" role="tabpanel" aria-labelledby="tab-templates" tabindex="0">
            <TemplatesView
              {templates}
              loading={loadingTemplates}
              startFromTemplate={startFromTemplateAction}
              duplicateTemplate={duplicateTemplateAction}
              deleteTemplate={deleteTemplateAction}
              {showToast}
            />
          </div>
        {:else if activeTab === 'devices'}
          <div id="panel-devices" role="tabpanel" aria-labelledby="tab-devices" tabindex="0">
            <TrustedDevicesView
              {trustedDevices}
              {loadingDevices}
              {pairingStatus}
              {pairingActionLoading}
              {rearmingLoading}
              loadTrustedDevices={loadTrustedDevices}
              removeDeviceAction={removeDeviceAction}
              setDeviceAutoApproveAction={toggleDeviceAutoApprove}
              setDevicePolicyAction={updateDevicePolicyAction}
              approvePairingAction={handleApprovePairing}
              denyPairingAction={handleDenyPairing}
              reArmPairingAction={handleReArmPairing}
              {showToast}
              {watchFoldersRevision}
            />
          </div>
        {:else if activeTab === 'history'}
          <div id="panel-history" role="tabpanel" aria-labelledby="tab-history" tabindex="0">
            <TransferHistoryView
              {historyRevision}
              {handleOpenDownloadFolder}
              {copyTextToClipboard}
              onReshared={() => refresh()}
              {showToast}
            />
          </div>
        {:else if activeTab === 'audit'}
          <div id="panel-audit" role="tabpanel" aria-labelledby="tab-audit" tabindex="0">
            <AuditHistoryView
              {auditEntries}
              totalEntries={auditTotal}
              loading={auditLoading}
              bind:filterType={auditFilterType}
              bind:filterOutcome={auditFilterOutcome}
              loadAuditLogs={loadAuditLogs}
              clearAuditLogsAction={clearAuditAction}
              {copyTextToClipboard}
              {showToast}
            />
          </div>
        {:else if activeTab === 'settings'}
          <div id="panel-settings" role="tabpanel" aria-labelledby="tab-settings" tabindex="0">
            <SettingsView
              bind:settingsState
              {interfaces}
              {networkState}
              {refreshingNetwork}
              onRefreshNetwork={refreshNetwork}
              {appVersionInfo}
              {updateAvailableBadge}
              {savingSettings}
              {settingsSavedAlert}
              {settingsError}
              {sleepInhibition}
              {storageStatus}
              onRefreshStorage={refreshStorageStatus}
              {handleSelectDownloadDir}
              {handleOpenDownloadFolder}
              {handleSaveSettings}
              {handleResetSettings}
              {applyTheme}
              openUpdateModal={() => { updateModalOpen = true }}
              requestedSection={requestedSettingsSection}
            />
          </div>
        {/if}
      </div>
    </div>
  </div>

  <!-- Connection Doctor Modal -->
  <ConnectionDoctorModal
    isOpen={doctorOpen}
    report={doctorReport}
    onClose={() => { doctorOpen = false }}
    onRegenerateQR={regenerateQRAction}
    onAction={(actionId) => {
      if (actionId === 'open_remote_settings') {
        requestedSettingsSection = 'network'
        switchTab('settings')
      }
    }}
  />

  {#if remoteSasPrompt}
    <div class="global-pairing-overlay" role="dialog" aria-modal="true" aria-label="Remote WebRTC SAS Verification">
      <div class="global-pairing-modal">
        
        <h3>{remoteSasPrompt.peerName || 'Remote Peer'} requests WebRTC access</h3><div class="global-pairing-badge">N Remote WebRTC Peer Verification</div>
        <p>Verify this 6-digit SAS code matches on the remote screen before approving:</p>
        <div class="global-pairing-sas" style="font-size: 1.75rem; font-weight: 500; letter-spacing: normal; margin: var(--space-sm) 0;">{remoteSasPrompt.sasCode}</div>
        <div style="display: flex; gap: var(--space-xs); justify-content: center;">
          <button type="button" class="button primary" on:click={async () => {
            const p = remoteSasPrompt
            remoteSasPrompt = null
            if (p) await ResolveRemoteSAS(p.peerId, true)
          }}>Approve Remote Peer</button>
          <button type="button" class="button ghost" on:click={async () => {
            const p = remoteSasPrompt
            remoteSasPrompt = null
            if (p) await ResolveRemoteSAS(p.peerId, false)
          }}>Deny</button>
        </div>
      </div>
    </div>
  {/if}

  <!-- Update Modal -->
  <UpdateModal
    isOpen={updateModalOpen}
    currentVersion={appVersionInfo?.version || '0.3.5.1'}
    onClose={() => { updateModalOpen = false }}
  />

  <!-- Global Trusted Device Pairing Prompt (shown regardless of active tab) -->
  {#if pairingStatus?.requiresApproval}
    <div class="global-pairing-overlay" role="dialog" aria-modal="true" aria-label="Device pairing verification">
      <div class="global-pairing-modal">
        
        <h3>{pairingStatus.deviceName || pairingStatus.clientId || 'Remote Device'} wants to pair</h3><div class="global-pairing-badge"> Trusted Device Pairing Request</div>
        <p>Confirm the 6-digit verification code matches on the remote screen before approving:</p>
        <div class="global-pairing-sas tabular">{pairingStatus.sas || '---'}</div>
        <div class="global-pairing-actions">
          <button
            type="button"
            class="button success"
            on:click={() => handleApprovePairing(pairingStatus?.requestId || '')}
            disabled={pairingActionLoading}
          >
            {pairingActionLoading ? 'Approving…' : 'Approve & Trust Device'}
          </button>
          <button
            type="button"
            class="button danger"
            on:click={() => handleDenyPairing(pairingStatus?.requestId || '')}
            disabled={pairingActionLoading}
          >
            Deny
          </button>
        </div>
      </div>
    </div>
  {/if}

  <!-- Global Toast Notification -->
  <div class="toast-fixed-container">
    <Toast message={toastMessage} type={toastType} onDismiss={dismissToast} />
  </div>
</div>
{/if}
