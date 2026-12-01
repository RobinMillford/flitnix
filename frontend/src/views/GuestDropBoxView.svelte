<script lang="ts">
  import type { main, guest } from '../../wailsjs/go/models'
  import { formatBytes, fmtTime, fmtRemaining } from '../utils'
  import MobileDevicePreview from '../components/MobileDevicePreview.svelte'
  import ConfirmModal from '../components/ConfirmModal.svelte'

  export let guestRoomState: main.GuestRoomStateView | null = null
  export let presets: guest.Preset[] = []
  export let selectedPresetId: string = ''
  export let guestTitle: string = 'Classroom Assignment'
  export let guestDescription: string = 'Submit your assignment files. Provide your student ID and notes.'
  export let guestCollisionPolicy: 'preserve_both' | 'reject' = 'preserve_both'
  export let guestFormSchema: guest.FormField[] = []
  export let guestDestDir: string = ''
  export let guestDurationMinutes: number = 60
  export let guestMode: 'upload_only' | 'download_only' | 'two_way' = 'upload_only'
  export let guestAutoApproveGuests: boolean = false
  export let guestPinCode: string = ''
  export let guestMaxDownloads: number = 0
  export let guestSharedPaths: string[] = []
  export let guestStarting: boolean = false
  export let guestCopiedLink: boolean = false
  export let exporting: boolean = false
  export let exportSuccessMsg: string = ''

  export let startRoom: () => void = () => {}
  export let endRoom: (id: string) => void = () => {}
  export let approveGuest: (id: string) => void = () => {}
  export let rejectGuest: (id: string) => void = () => {}
  export let revokeGuest: (id: string) => void = () => {}
  export let approveUpload: (uploadId: string) => void = () => {}
  export let rejectUpload: (uploadId: string) => void = () => {}
  export let pickDestination: () => void = () => {}
  export let openFolder: () => void = () => {}
  export let pickShareFiles: () => void = () => {}
  export let pickShareFolder: () => void = () => {}
  export let removeStagedSharePath: (index: number) => void = () => {}
  export let removeSharedSource: (id: string) => void = () => {}
  export let exportCollection: (roomId: string) => void = () => {}
  export let copyGuestLink: (url: string | undefined) => void = () => {}
  export let copyTextToClipboard: (text: string) => void = () => {}
  export let showToast: (msg: string, type?: any) => void = () => {}

  function fmtMode(mode?: string): string {
    if (mode === 'download_only') return 'Download Only'
    if (mode === 'two_way') return 'Two-Way'
    return 'Upload Only'
  }

  let wizardStep: 1 | 2 | 3 = 1
  let confirmEndRoomOpen = false

  $: isRoomActive = !!(guestRoomState?.room && guestRoomState.room.state !== 'ended' && guestRoomState.room.state !== 'expired' && guestRoomState.room.state !== 'Ended')

  function selectPreset(preset: guest.Preset) {
    selectedPresetId = preset.id
    guestTitle = preset.title
    guestDescription = preset.description
    guestCollisionPolicy = preset.collisionPolicy === 'reject' ? 'reject' : 'preserve_both'
    guestFormSchema = [...(preset.formSchema || [])]
  }

  function handleEndRoomConfirm() {
    if (guestRoomState?.room?.id) {
      endRoom(guestRoomState.room.id)
      showToast('Guest drop box room ended', 'info')
    }
  }

  function toggleField(label: string, defaultType: string = 'text') {
    const idx = guestFormSchema.findIndex((f) => f.label.toLowerCase() === label.toLowerCase())
    if (idx >= 0) {
      guestFormSchema = guestFormSchema.filter((_, i) => i !== idx)
    } else {
      guestFormSchema = [
        ...guestFormSchema,
        {
          id: `field_${Date.now()}`,
          label,
          type: defaultType,
          required: true,
          placeholder: `Enter ${label.toLowerCase()}…`
        } as guest.FormField
      ]
    }
  }

  function hasField(label: string): boolean {
    return guestFormSchema.some((f) => f.label.toLowerCase() === label.toLowerCase())
  }
</script>

<div class="guest-view-container">
  {#if !isRoomActive}
    <!-- =====================================================================
         GUEST ROOM SETUP WIZARD (3-Step Guided Flow)
         ===================================================================== -->
    <div class="wizard-container">
      <!-- Step Navigation Header -->
      <div class="wizard-stepper-bar">
        <button
          type="button"
          class="step-nav-btn"
          class:active={wizardStep === 1}
          class:completed={wizardStep > 1}
          on:click={() => { wizardStep = 1 }}
        >
          <span class="step-num">1</span>
          <span class="step-label">Room & Presets</span>
        </button>

        <div class="stepper-line" class:filled={wizardStep > 1}></div>

        <button
          type="button"
          class="step-nav-btn"
          class:active={wizardStep === 2}
          class:completed={wizardStep > 2}
          on:click={() => { wizardStep = 2 }}
        >
          <span class="step-num">2</span>
          <span class="step-label">Guest Experience</span>
        </button>

        <div class="stepper-line" class:filled={wizardStep > 2}></div>

        <button
          type="button"
          class="step-nav-btn"
          class:active={wizardStep === 3}
          on:click={() => { wizardStep = 3 }}
        >
          <span class="step-num">3</span>
          <span class="step-label">Storage & Launch</span>
        </button>
      </div>

      <!-- STEP 1: ROOM & PRESETS -->
      {#if wizardStep === 1}
        <div class="step-card">
          <div class="step-header">
            <h3>Choose a Workflow Preset</h3>
            <p>Select a preconfigured room setup or customize your own collection title and description.</p>
          </div>

          <!-- Preset Cards Grid -->
          <div class="preset-cards-grid">
            {#each presets as p (p.id)}
              <button
                type="button"
                class="preset-tile"
                class:selected={selectedPresetId === p.id}
                on:click={() => selectPreset(p)}
              >
                <div class="preset-icon">
                  {#if p.id.includes('classroom') || p.title.toLowerCase().includes('class')}
                    C
                  {:else if p.id.includes('photo') || p.title.toLowerCase().includes('photo')}
                    P
                  {:else if p.id.includes('meeting') || p.title.toLowerCase().includes('meeting')}
                    M
                  {:else if p.id.includes('team') || p.title.toLowerCase().includes('team')}
                    G
                  {:else}
                    F
                  {/if}
                </div>
                <div class="preset-info">
                  <strong>{p.title}</strong>
                  <p>{p.description}</p>
                </div>
                <div class="preset-check">
                  {selectedPresetId === p.id ? '' : ''}
                </div>
              </button>
            {/each}
          </div>

          <div class="form-section-group">
            <div class="form-row">
              <span class="subhead-label">Room Sharing Mode</span>
              <div class="policy-radio-group" style="grid-template-columns: repeat(3, 1fr);">
                <label class="policy-choice" class:selected={guestMode === 'upload_only'}>
                  <input type="radio" name="room-mode" value="upload_only" bind:group={guestMode} />
                  <div>
                    <strong>Upload Only</strong>
                    <span>Existing drop box: guests submit files after join &amp; file approval.</span>
                  </div>
                </label>
                <label class="policy-choice" class:selected={guestMode === 'download_only'}>
                  <input type="radio" name="room-mode" value="download_only" bind:group={guestMode} />
                  <div>
                    <strong>Download Only</strong>
                    <span>Broadcast host files/folders to attendees. Guest uploads disabled.</span>
                  </div>
                </label>
                <label class="policy-choice" class:selected={guestMode === 'two_way'}>
                  <input type="radio" name="room-mode" value="two_way" bind:group={guestMode} />
                  <div>
                    <strong>Two-Way</strong>
                    <span>Guests download host files and submit uploads (both approvals active).</span>
                  </div>
                </label>
              </div>
            </div>

            <div class="form-row">
              <label for="guest-room-title">Collection Title <span class="req">*</span></label>
              <input
                id="guest-room-title"
                type="text"
                class="text-input"
                bind:value={guestTitle}
                placeholder="e.g. Midterm Assignment Submissions"
              />
            </div>

            <div class="form-row">
              <label for="guest-room-desc">Description & Instructions</label>
              <textarea
                id="guest-room-desc"
                class="text-input"
                style="height: 60px;"
                bind:value={guestDescription}
                placeholder="Instructions displayed to guests when opening the upload room…"
              ></textarea>
            </div>
          </div>

          <div class="wizard-footer-actions right">
            <button
              type="button"
              class="button primary"
              on:click={() => { wizardStep = 2 }}
              disabled={!guestTitle.trim()}
            >
              Continue to guest experience
            </button>
          </div>
        </div>

      <!-- STEP 2: GUEST EXPERIENCE & LIVE MOBILE PREVIEW -->
      {:else if wizardStep === 2}
        <div class="step-card step-two-layout">
          <div class="form-side-column">
            <div class="step-header">
              <h3>{guestMode === 'download_only' ? 'Select Files & Access Rules' : 'Configure Guest Submission & Access'}</h3>
              <p>
                {#if guestMode === 'download_only'}
                  Choose files or folders to broadcast to attendees via the room QR code.
                {:else if guestMode === 'two_way'}
                  Configure host files to broadcast and submission fields for guest uploads.
                {:else}
                  Choose what information attendees must provide before uploading files to this computer.
                {/if}
              </p>
            </div>

            {#if guestMode !== 'upload_only'}
              <div class="option-subcard">
                <span class="subcard-title">Host Files to Share ({guestSharedPaths.length})</span>
                <p class="subcard-desc">Only explicitly added files or folders are accessible to approved guests in this room.</p>
                <div class="path-actions" style="margin-bottom: var(--space-xs);">
                  <button type="button" class="button secondary small" on:click={pickShareFiles}>+ Add Files</button>
                  <button type="button" class="button secondary small" on:click={pickShareFolder}>+ Add Folder</button>
                </div>
                {#if guestSharedPaths.length > 0}
                  <div class="fields-list-box">
                    {#each guestSharedPaths as sp, idx (`${sp}-${idx}`)}
                      <div class="field-item-row">
                        <div class="field-drag-label">
                          <strong style="word-break: break-all;">{sp}</strong>
                        </div>
                        <button type="button" class="remove-field-btn" on:click={() => removeStagedSharePath(idx)} title="Remove">&times;</button>
                      </div>
                    {/each}
                  </div>
                {:else}
                  <div class="empty-fields-note">No files selected yet. You can also add files after starting the room.</div>
                {/if}
              </div>
            {/if}

            <div class="option-subcard">
              <label style="display:flex; align-items:flex-start; gap: var(--space-xs); cursor:pointer; font-size:12.5px; font-weight: 500;">
                <input
                  type="checkbox"
                  checked={!guestAutoApproveGuests}
                  on:change={(e) => { guestAutoApproveGuests = !(e.currentTarget as HTMLInputElement).checked }}
                />
                <span>
                  Require host approval for each guest joining
                  <span style="display:block; font-weight:400; font-size:11.5px; color:var(--text-secondary); margin-top: var(--space-3xs);">
                    Recommended. Incoming uploaded files always require separate host file approval regardless of join approval.
                  </span>
                </span>
              </label>
            </div>

            {#if guestMode !== 'download_only'}
            <!-- Field Toggles -->
            <div class="fields-picker-box">
              <span class="subhead-label">Standard Submission Fields:</span>
              <div class="field-chips-row">
                <button
                  type="button"
                  class="field-toggle-chip"
                  class:active={hasField('Student ID')}
                  on:click={() => toggleField('Student ID')}
                >
                  {hasField('Student ID') ? '' : '+'} Student ID
                </button>
                <button
                  type="button"
                  class="field-toggle-chip"
                  class:active={hasField('Full Name')}
                  on:click={() => toggleField('Full Name')}
                >
                  {hasField('Full Name') ? '' : '+'} Full Name
                </button>
                <button
                  type="button"
                  class="field-toggle-chip"
                  class:active={hasField('Topic / Title')}
                  on:click={() => toggleField('Topic / Title')}
                >
                  {hasField('Topic / Title') ? '' : '+'} Topic / Title
                </button>
                <button
                  type="button"
                  class="field-toggle-chip"
                  class:active={hasField('Submission Notes')}
                  on:click={() => toggleField('Submission Notes', 'textarea')}
                >
                  {hasField('Submission Notes') ? '' : '+'} Submission Notes
                </button>
              </div>
            </div>

            <!-- Active Form Fields List -->
            <div class="active-fields-summary">
              <span class="subhead-label">Configured Fields ({guestFormSchema.length}):</span>
              {#if guestFormSchema.length > 0}
                <div class="fields-list-box">
                  {#each guestFormSchema as field, idx (field.id || idx)}
                    <div class="field-item-row">
                      <div class="field-drag-label">
                        <strong>{field.label}</strong>
                        <span class="field-type-tag">{field.type}</span>
                      </div>
                      <button
                        type="button"
                        class="remove-field-btn"
                        on:click={() => { guestFormSchema = guestFormSchema.filter((_, i) => i !== idx) }}
                        title="Remove field"
                      >
                        ×
                      </button>
                    </div>
                  {/each}
                </div>
              {:else}
                <div class="empty-fields-note">No fields configured. Guests will upload files with default nickname only.</div>
              {/if}
            </div>
            {/if}

            <div class="wizard-footer-actions">
              <button type="button" class="button ghost" on:click={() => { wizardStep = 1 }}>
                ← Back to Presets
              </button>
              <button type="button" class="button primary" on:click={() => { wizardStep = 3 }}>
                Continue to storage and launch
              </button>
            </div>
          </div>

          <!-- LIVE MOBILE PREVIEW -->
          <div class="preview-side-column">
            <div class="preview-label-tag">Live Attendee Mobile Preview</div>
            <MobileDevicePreview
              title={guestTitle}
              description={guestDescription}
              fields={guestFormSchema}
              durationMinutes={guestDurationMinutes}
            />
          </div>
        </div>

      <!-- STEP 3: STORAGE, DURATION & LAUNCH -->
      {:else if wizardStep === 3}
        <div class="step-card">
          <div class="step-header">
            <h3>Storage & Room Duration</h3>
            <p>Define destination folder, duplicate collision handling, and room expiration.</p>
          </div>

          <div class="storage-options-grid">
            <!-- Destination Folder Card -->
            <div class="option-subcard">
              <span class="subcard-title">Destination Folder</span>
              <p class="subcard-desc">Files uploaded by guests will be saved into private subfolders under this directory.</p>
              <div class="path-display-box">
                <span class="path-text" title={guestDestDir}>{guestDestDir || 'Downloads/Flitnix'}</span>
                <div class="path-actions">
                  <button type="button" class="button secondary small" on:click={pickDestination}>
                    Change Folder…
                  </button>
                  <button type="button" class="button ghost small" on:click={openFolder}>
                    Open Folder
                  </button>
                </div>
              </div>
            </div>

            <!-- Collision Policy Card -->
            <div class="option-subcard">
              <span class="subcard-title">File Duplicate Policy</span>
              <p class="subcard-desc">Choose how the server behaves when a guest uploads a file with a name that already exists.</p>
              <div class="policy-radio-group">
                <label class="policy-choice" class:selected={guestCollisionPolicy === 'preserve_both'}>
                  <input
                    type="radio"
                    name="collision"
                    value="preserve_both"
                    bind:group={guestCollisionPolicy}
                  />
                  <div>
                    <strong>Preserve Both (Recommended)</strong>
                    <span>Automatically numbers duplicates: <code>report (1).pdf</code></span>
                  </div>
                </label>
                <label class="policy-choice" class:selected={guestCollisionPolicy === 'reject'}>
                  <input
                    type="radio"
                    name="collision"
                    value="reject"
                    bind:group={guestCollisionPolicy}
                  />
                  <div>
                    <strong>Strict Reject</strong>
                    <span>Rejects duplicate uploads to prevent multiple versions.</span>
                  </div>
                </label>
              </div>
            </div>

            <!-- Room Duration Selector -->
            <div class="option-subcard">
              <span class="subcard-title">Room Active Duration</span>
              <p class="subcard-desc">After this duration, the room expires automatically and stops accepting guest connections.</p>
              <div class="duration-pills-row">
                {#each [5, 15, 30, 60, 120, 240, 1440] as mins}
                  <button
                    type="button"
                    class="duration-pill"
                    class:active={guestDurationMinutes === mins}
                    on:click={() => { guestDurationMinutes = mins }}
                  >
                    {mins >= 60 ? `${mins / 60} ${mins === 60 ? 'Hour' : 'Hours'}` : `${mins} Minutes`}
                  </button>
                {/each}
              </div>
            </div>

            <!-- Access PIN & Download Limit -->
            <div class="option-subcard">
              <span class="subcard-title">Access Controls (PIN &amp; Download Limit)</span>
              <p class="subcard-desc">Optionally require a PIN to join this room (never embedded in the QR code) or cap total host-file downloads.</p>
              <div style="display:grid; grid-template-columns: minmax(0, 1fr) 1fr; gap: var(--space-sm);">
                <div>
                  <label for="guest-pin-input" style="font-size:12px; font-weight: 500; display:block; margin-bottom: var(--space-2xs);">Room PIN (Optional)</label>
                  <input
                    id="guest-pin-input"
                    type="password"
                    class="text-input compact"
                    maxlength="32"
                    bind:value={guestPinCode}
                    placeholder="4-32 chars (blank = none)"
                  />
                </div>
                {#if guestMode !== 'upload_only'}
                  <div>
                    <label for="guest-dl-limit" style="font-size:12px; font-weight: 500; display:block; margin-bottom: var(--space-2xs);">Download Cap</label>
                    <select id="guest-dl-limit" class="text-input compact" bind:value={guestMaxDownloads}>
                      <option value={0}>Unlimited</option>
                      <option value={1}>1 Download</option>
                      <option value={5}>5 Downloads</option>
                      <option value={25}>25 Downloads</option>
                      <option value={50}>50 Downloads</option>
                    </select>
                  </div>
                {/if}
              </div>
            </div>
          </div>

          <!-- Launch Summary Strip -->
          <div class="launch-summary-strip">
            <div class="summary-meta">
              <strong>Ready to launch: {guestTitle} ({fmtMode(guestMode)})</strong>
              <span>Duration: {guestDurationMinutes} min, {guestMode !== 'download_only' ? `${guestFormSchema.length} fields, ` : ''}{guestMode !== 'upload_only' ? `${guestSharedPaths.length} shared, ` : ''}{guestAutoApproveGuests ? 'Open join' : 'Host join approval'}</span>
            </div>
            <button
              type="button"
              class="button primary large"
              on:click={startRoom}
              disabled={guestStarting || !guestTitle.trim()}
            >
              {guestStarting ? 'Launching Room…' : 'Start Guest Drop Box Room'}
            </button>
          </div>

          <div class="wizard-footer-actions">
            <button type="button" class="button ghost" on:click={() => { wizardStep = 2 }}>
              ← Back to Guest Experience
            </button>
          </div>
        </div>
      {/if}
    </div>

  {:else}
    <!-- =====================================================================
         ACTIVE GUEST ROOM COMMAND CENTER DASHBOARD
         ===================================================================== -->
    <div class="active-room-dashboard">
      <!-- Active Room Header Banner -->
      <div class="dashboard-header-card">
        <div class="dash-title-group">
          <div class="dash-status-row">
            <span class="active-pulse-badge">
              <span class="chip-pulse active"></span>
              Live {fmtMode(guestRoomState?.room?.mode)} Room
            </span>
            {#if guestRoomState?.room?.pinRequired}
              <span class="countdown-chip"> PIN Protected</span>
            {/if}
            {#if (guestRoomState?.room?.maxDownloads ?? 0) > 0}
              <span class="countdown-chip tabular">
                {guestRoomState?.room?.remainingDownloads}/{guestRoomState?.room?.maxDownloads} Downloads left
              </span>
            {/if}
            {#if guestRoomState?.room?.expiresAt}
              <span class="countdown-chip tabular">
                {fmtRemaining(guestRoomState.room.expiresAt)}
              </span>
            {/if}
          </div>
          <h2>{guestRoomState?.room?.title || 'Guest Drop Box'}</h2>
          <p>{guestRoomState?.room?.description || 'Upload files directly to this computer.'}</p>
        </div>

        <div class="dash-header-actions">
          <button
            type="button"
            class="button secondary small"
            on:click={() => exportCollection(guestRoomState?.room?.id || '')}
            disabled={exporting}
          >
            {exporting ? 'Exporting…' : 'Export Collection (ZIP)'}
          </button>
          <button
            type="button"
            class="button danger small"
            on:click={() => { confirmEndRoomOpen = true }}
          >
            End Room
          </button>
        </div>
      </div>

      {#if exportSuccessMsg}
        <div class="alert success" style="margin-bottom: var(--space-md);">
          <span></span>
          <span>{exportSuccessMsg}</span>
        </div>
      {/if}

      <!-- Quick QR & Share Hub -->
      <div class="active-room-hub-grid">
        <div class="room-qr-card">
          <div class="qr-display-frame">
            {#if guestRoomState?.room?.qrDataUrl}
              <img src={guestRoomState.room.qrDataUrl} alt="Room QR Code" class="room-qr-img" />
            {:else}
              <div class="qr-placeholder">Generating QR…</div>
            {/if}
          </div>
          <span class="qr-subtext">Display on classroom projector or meeting screen</span>
        </div>

        <div class="room-link-details-card">
          <h4>Invite Attendees</h4>
          <p>Guests can join by scanning the QR code, or by navigating to this link in any browser on the same Wi-Fi:</p>

          <div class="invite-url-box">
            <span class="invite-url tabular">{guestRoomState?.room?.inviteUrl || 'http://…'}</span>
            <button
              type="button"
              class="button ghost small copy-btn"
              on:click={() => { copyGuestLink(guestRoomState?.room?.inviteUrl); showToast('Copied invite link', 'success'); }}
            >
              {guestCopiedLink ? ' Copied' : 'Copy Link'}
            </button>
          </div>

          <div class="room-stats-summary-row" style={guestRoomState?.room?.allowsDownload ? 'grid-template-columns: repeat(4, 1fr);' : ''}>
            <div class="stat-box">
              <span class="stat-num tabular">{guestRoomState?.pendingGuests?.length || 0}</span>
              <span class="stat-lbl">Pending Guests</span>
            </div>
            <div class="stat-box">
              <span class="stat-num tabular">{guestRoomState?.approvedGuests?.length || 0}</span>
              <span class="stat-lbl">Connected</span>
            </div>
            {#if guestRoomState?.room?.allowsUpload !== false}
              <div class="stat-box">
                <span class="stat-num tabular">{guestRoomState?.recentUploads?.length || 0}</span>
                <span class="stat-lbl">Files Received</span>
              </div>
            {/if}
            {#if guestRoomState?.room?.allowsDownload}
              <div class="stat-box">
                <span class="stat-num tabular">{guestRoomState?.room?.downloadCount || 0}</span>
                <span class="stat-lbl">Downloads ({guestRoomState?.room?.activeDownloads || 0} active)</span>
              </div>
            {/if}
          </div>
        </div>
      </div>

      <!-- Live Guests & Uploads Activity -->
      <div class="room-activity-grid">
        <!-- Left: Pending Approvals & Guests -->
        <div class="activity-column">
          <!-- Pending Uploads Awaiting Approval -->
          {#if (guestRoomState?.pendingUploads?.length || 0) > 0}
            <div class="activity-card" style="border-color: var(--amber);">
              <div class="act-card-head">
                <h4 style="color: var(--warning-text);">Pending Upload Approvals</h4>
                <span class="count-pill">{guestRoomState?.pendingUploads?.length}</span>
              </div>
              <div class="act-list">
                {#each (guestRoomState?.pendingUploads || []) as u (u.id)}
                  <div class="pending-guest-row">
                    <div class="guest-avatar">F</div>
                    <div class="guest-meta">
                      <strong>{u.fileName}</strong>
                      <span class="tabular">From {u.guestName || 'Guest'}, {formatBytes(u.size)}</span>
                    </div>
                    <div class="guest-row-actions">
                      <button type="button" class="button success small" on:click={() => approveUpload(u.id)}>
                        Approve
                      </button>
                      <button type="button" class="button danger small" on:click={() => rejectUpload(u.id)}>
                        Reject
                      </button>
                    </div>
                  </div>
                {/each}
              </div>
            </div>
          {/if}

          <!-- Pending Join Requests -->
          <div class="activity-card">
            <div class="act-card-head">
              <h4>Pending Guest Approvals</h4>
              <span class="count-pill">{guestRoomState?.pendingGuests?.length || 0}</span>
            </div>
            <div class="act-list">
              {#each (guestRoomState?.pendingGuests || []) as g (g.id)}
                <div class="pending-guest-row">
                  <div class="guest-avatar">U</div>
                  <div class="guest-meta">
                    <strong>{g.nickname || 'Guest'}</strong>
                    <span class="tabular">Requested {fmtTime(g.createdAt)}</span>
                  </div>
                  <div class="guest-row-actions">
                    <button type="button" class="button success small" on:click={() => approveGuest(g.id)}>
                      Approve
                    </button>
                    <button type="button" class="button danger small" on:click={() => rejectGuest(g.id)}>
                      Reject
                    </button>
                  </div>
                </div>
              {:else}
                <div class="empty-compact">No pending guest join requests.</div>
              {/each}
            </div>
          </div>

          <!-- Connected Guests -->
          <div class="activity-card">
            <div class="act-card-head">
              <h4>Connected Guests</h4>
              <span class="count-pill">{guestRoomState?.approvedGuests?.length || 0}</span>
            </div>
            <div class="act-list">
              {#each (guestRoomState?.approvedGuests || []) as g (g.id)}
                <div class="connected-guest-row">
                  <div class="guest-avatar connected"></div>
                  <div class="guest-meta">
                    <strong>{g.nickname}</strong>
                    <span class="tabular">Connected {fmtTime(g.createdAt)}</span>
                  </div>
                  <button type="button" class="button ghost small" on:click={() => revokeGuest(g.id)}>
                    Revoke
                  </button>
                </div>
              {:else}
                <div class="empty-compact">No guests connected yet.</div>
              {/each}
            </div>
          </div>
        </div>

        <!-- Right: Shared Broadcast Files & Received Uploads -->
        <div class="activity-column">
          {#if guestRoomState?.room?.allowsDownload}
            <div class="activity-card">
              <div class="act-card-head">
                <h4>Shared by Host</h4>
                <div class="head-right">
                  <span class="count-pill">{guestRoomState?.room?.sharedSources?.length || 0}</span>
                  <button type="button" class="button secondary small" on:click={pickShareFiles}>+ Files</button>
                  <button type="button" class="button secondary small" on:click={pickShareFolder}>+ Folder</button>
                </div>
              </div>
              <div class="act-list">
                {#each (guestRoomState?.room?.sharedSources || []) as src (src.id)}
                  <div class="upload-file-row">
                    <div class="file-icon-box">{src.kind === 'folder' ? 'F' : 'F'}</div>
                    <div class="file-meta-col">
                      <strong>{src.name}</strong>
                      <span class="file-sub-info tabular">{src.kind === 'folder' ? `${src.itemCount} items, ` : ''}{formatBytes(src.totalBytes)}</span>
                    </div>
                    <button type="button" class="button ghost small" on:click={() => removeSharedSource(src.id)}>
                      Remove
                    </button>
                  </div>
                {:else}
                  <div class="empty-compact">No host files shared yet. Click + Files or + Folder to broadcast to approved guests.</div>
                {/each}
              </div>
            </div>
          {/if}

          {#if guestRoomState?.room?.allowsUpload !== false}
          <div class="activity-card">
            <div class="act-card-head">
              <h4>Received Uploads</h4>
              <div class="head-right">
                <span class="count-pill">{guestRoomState?.recentUploads?.length || 0}</span>
                <button type="button" class="button ghost small" on:click={openFolder}>
                  Open Folder
                </button>
              </div>
            </div>

            <div class="act-list">
              {#each (guestRoomState?.recentUploads || []) as up (up.id)}
                <div class="upload-file-row">
                  <div class="file-icon-box">F</div>
                  <div class="file-meta-col">
                    <strong>{up.fileName}</strong>
                    <span class="file-sub-info tabular">
                      From {up.guestName || 'Guest'}, {formatBytes(up.size)}, {fmtTime(up.createdAt)}
                    </span>
                    {#if up.sha256}
                      <button
                        type="button"
                        class="sha-copy-chip tabular"
                        on:click={() => { copyTextToClipboard(up.sha256 || ''); showToast('Copied SHA-256', 'info'); }}
                      >
                        SHA256: {up.sha256.slice(0, 10)}…
                      </button>
                    {/if}
                  </div>
                  <span class="upload-status-tag {up.state}">{up.state}</span>
                </div>
              {:else}
                <div class="empty-compact">No files received in this room yet.</div>
              {/each}
            </div>
          </div>
          {/if}
        </div>
      </div>
    </div>
  {/if}
</div>

<!-- End Room Confirmation Modal -->
<ConfirmModal
  isOpen={confirmEndRoomOpen}
  title="End Guest Drop Box Room?"
  message="Ending the room immediately stops accepting new guests and file uploads. Existing received files will be kept safely on disk."
  confirmText="End Room"
  danger={true}
  onConfirm={handleEndRoomConfirm}
  onCancel={() => { confirmEndRoomOpen = false }}
/>

<style>
  .guest-view-container {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  /* WIZARD STEPPER */
  .wizard-stepper-bar {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-md);
    padding: var(--space-sm) var(--space-lg);
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    margin-bottom: var(--space-xs);
  }

  .step-nav-btn {
    display: inline-flex;
    align-items: center;
    gap: var(--space-xs);
    background: transparent;
    border: none;
    cursor: pointer;
    padding: var(--space-2xs) var(--space-sm);
    border-radius: 0;
    color: var(--text-muted);
    font-size: 13.5px;
    font-weight: 500;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
  }

  .step-nav-btn.active {
    color: var(--color-ink);
    background: transparent;
    border-bottom: 2px solid var(--color-ink);
  }

  .step-nav-btn.completed {
    color: var(--success);
  }

  .step-num {
    width: 24px;
    height: 24px;
    border-radius: 0;
    border: var(--rule-hair) solid var(--color-rule-2);
    background: var(--color-paper);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 0.75rem;
    font-weight: 500;
    color: inherit;
  }

  .step-nav-btn.active .step-num {
    background: var(--color-ink);
    color: var(--color-paper);
    border-color: var(--color-ink);
  }

  .step-nav-btn.completed .step-num {
    background: transparent;
    color: var(--color-ink);
    border-color: var(--color-rule-2);
  }

  .stepper-line {
    width: 48px;
    height: 2px;
    background: var(--border-base);
    border-radius: 0;
  }

  .stepper-line.filled {
    background: var(--success);
  }

  /* Narrow windows: drop the connector rules and give each step an equal
     column, so the three steps wrap their labels instead of overflowing. */
  @media (max-width: 48rem) {
    .wizard-stepper-bar {
      display: grid;
      grid-template-columns: repeat(3, minmax(0, 1fr));
      gap: var(--space-2xs);
      padding: var(--space-2xs);
    }

    .stepper-line {
      display: none;
    }

    .step-nav-btn {
      justify-content: flex-start;
      padding: var(--space-2xs);
      font-size: 12px;
      line-height: 1.3;
    }

    .step-num {
      flex: 0 0 auto;
    }
  }

  /* STEP CARD */
  .step-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-lg) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .step-header h3 {
    margin: 0 0 var(--space-2xs);
    font-size: 18px;
    font-weight: 500;
  }

  .step-header p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
  }

  /* PRESETS GRID */
  .preset-cards-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: var(--space-sm);
  }

  .preset-tile {
    min-height: 6rem;
    background: var(--bg-surface-elevated);
    border: 1.5px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-sm);
    text-align: left;
    cursor: pointer;
    display: flex;
    align-items: flex-start;
    gap: var(--space-sm);
    position: relative;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
  }

  .preset-tile:hover {
    border-color: var(--accent);
  }

  .preset-tile.selected {
    border-color: var(--accent);
    background: var(--bg-surface-selected);
  }

  .preset-icon {
    font-size: 24px;
  }

  .preset-info strong {
    font-size: 13.5px;
    display: block;
    margin-bottom: var(--space-3xs);
    color: var(--text-primary);
  }

  .preset-info p {
    margin: 0;
    font-size: 11.5px;
    color: var(--text-secondary);
    line-height: 1.35;
  }

  .preset-check {
    position: absolute;
    top: 10px;
    right: 12px;
    font-weight: 500;
    color: var(--accent);
  }

  .form-section-group {
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .form-row {
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
  }

  .form-row label {
    font-size: 12.5px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .req {
    color: var(--danger);
  }

  .wizard-footer-actions {
    display: flex;
    justify-content: space-between;
    align-items: center;
    border-top: 1px solid var(--border-base);
    padding-top: var(--space-md);
  }

  .wizard-footer-actions.right {
    justify-content: flex-end;
  }

  /* STEP 2: SPLIT LAYOUT */
  .step-two-layout {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 320px;
    gap: var(--space-lg);
  }

  @media (max-width: 900px) {
    .step-two-layout {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .form-side-column {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .subhead-label {
    font-size: 12px;
    font-weight: 500;
    text-transform: none;
    letter-spacing: 0.03em;
    color: var(--text-muted);
    display: block;
    margin-bottom: var(--space-xs);
  }

  .field-chips-row {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-xs);
  }

  .field-toggle-chip {
    padding: var(--space-2xs) var(--space-sm);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    font-size: 12px;
    font-weight: 500;
    color: var(--text-secondary);
    cursor: pointer;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
  }

  .field-toggle-chip:hover {
    border-color: var(--accent);
  }

  .field-toggle-chip.active {
    background: var(--accent-subtle);
    border-color: var(--accent);
    color: var(--accent);
  }

  .fields-list-box {
    display: flex;
    flex-direction: column;
    gap: var(--space-2xs);
  }

  .field-item-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
  }

  .field-drag-label {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
  }

  .field-drag-label strong {
    font-size: 12.5px;
  }

  .field-type-tag {
    font-size: 10px;
    background: var(--bg-surface-secondary);
    padding: 1px var(--space-2xs);
    border-radius: 0;
    color: var(--text-muted);
  }

  .remove-field-btn {
    background: transparent;
    border: none;
    font-size: 18px;
    color: var(--text-muted);
    cursor: pointer;
  }

  .remove-field-btn:hover {
    color: var(--danger);
  }

  .empty-fields-note {
    font-size: 12px;
    color: var(--text-muted);
    font-style: italic;
  }

  .preview-side-column {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-xs);
  }

  .preview-label-tag {
    font-size: 11px;
    font-weight: 500;
    text-transform: none;
    color: var(--text-muted);
  }

  /* STEP 3: STORAGE & DURATION */
  .storage-options-grid {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .option-subcard {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md);
  }

  .subcard-title {
    font-size: 13.5px;
    font-weight: 500;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .subcard-desc {
    margin: 0 0 var(--space-sm);
    font-size: 12px;
    color: var(--text-secondary);
  }

  .path-display-box {
    display: flex;
    align-items: center;
    justify-content: space-between;
    background: var(--bg-surface-input);
    border: 1px solid var(--border-input);
    border-radius: 0;
    padding: var(--space-xs) var(--space-sm);
    gap: var(--space-sm);
  }

  .path-text {
    font-family: var(--font-ui);
    font-size: 12px;
    color: var(--text-primary);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .path-actions {
    display: flex;
    gap: var(--space-2xs);
  }

  .policy-radio-group {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 1fr;
    gap: var(--space-sm);
  }

  /* The sharing-mode row sets its own three-up inline grid; stack it on narrow
     windows so each choice keeps a readable measure. */
  @media (max-width: 48rem) {
    .policy-radio-group {
      grid-template-columns: minmax(0, 1fr) !important;
    }
  }

  .policy-choice {
    display: flex;
    align-items: flex-start;
    gap: var(--space-xs);
    padding: var(--space-sm);
    background: var(--bg-surface);
    border: 1.5px solid var(--border-base);
    border-radius: 0;
    cursor: pointer;
  }

  .policy-choice.selected {
    border-color: var(--accent);
    background: var(--bg-surface-selected);
  }

  .policy-choice strong {
    font-size: 12.5px;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .policy-choice span {
    font-size: 11.5px;
    color: var(--text-secondary);
  }

  .duration-pills-row {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-xs);
  }

  .duration-pill {
    padding: var(--space-2xs) var(--space-sm);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    font-size: 12px;
    font-weight: 500;
    color: var(--text-secondary);
    cursor: pointer;
    transition: color var(--dur-micro) var(--ease-out), background-color var(--dur-micro) var(--ease-out), border-color var(--dur-micro) var(--ease-out);
  }

  .duration-pill.active {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-text);
  }

  .launch-summary-strip {
    display: flex;
    justify-content: space-between;
    align-items: center;
    background: var(--accent-subtle);
    border: 1px solid var(--accent-border);
    border-radius: 0;
    padding: var(--space-md) var(--space-md);
    margin-top: var(--space-xs);
  }

  .summary-meta strong {
    display: block;
    font-size: 14px;
  }

  .summary-meta span {
    font-size: 12px;
    color: var(--text-secondary);
  }

  /* ACTIVE DASHBOARD */
  .active-room-dashboard {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .dashboard-header-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    justify-content: space-between;
    align-items: center;
    box-shadow: none;
  }

  .dash-status-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    margin-bottom: var(--space-2xs);
  }

  .active-pulse-badge {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2xs);
    padding: var(--space-3xs) var(--space-xs);
    border-radius: 0;
    background: var(--success-subtle);
    color: var(--success);
    font-size: 11.5px;
    font-weight: 500;
  }

  .countdown-chip {
    font-size: 12px;
    font-weight: 500;
    color: var(--text-secondary);
  }

  .dash-title-group h2 {
    margin: 0 0 var(--space-2xs);
    font-size: 20px;
    font-weight: 500;
  }

  .dash-title-group p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
  }

  .dash-header-actions {
    display: flex;
    gap: var(--space-xs);
  }

  .active-room-hub-grid {
    display: grid;
    grid-template-columns: 220px minmax(0, 1fr);
    gap: var(--space-md);
  }

  .active-room-hub-grid h2, .active-room-hub-grid h3 {
    overflow-wrap: break-word;
    min-width: 0;
  }

  .active-room-hub-grid h3, .active-room-hub-grid h4, .active-room-hub-grid .room-title {
    overflow-wrap: break-word;
    min-width: 0;
  }

  .room-qr-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md);
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-xs);
    text-align: center;
  }

  .qr-display-frame {
    width: 170px;
    height: 170px;
    background: var(--color-paper);
    padding: var(--space-2xs);
    border-radius: 0;
    border: 2px solid var(--border-base);
    box-shadow: none;
    display: flex;
    align-items: center;
    justify-content: center;
  }

  .room-qr-img {
    width: 100%;
    height: 100%;
    object-fit: contain;
  }

  .qr-subtext {
    font-size: 11px;
    color: var(--text-muted);
  }

  .room-link-details-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .room-link-details-card h4 {
    margin: 0;
    font-size: 16px;
    font-weight: 500;
  }

  .room-link-details-card p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
  }

  .invite-url-box {
    display: flex;
    align-items: center;
    justify-content: space-between;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-xs) var(--space-sm);
  }

  .invite-url {
    font-family: var(--font-ui);
    font-size: 13.5px;
    color: var(--accent);
    font-weight: 500;
  }

  .room-stats-summary-row {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: var(--space-sm);
    margin-top: var(--space-2xs);
  }

  .stat-box {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    padding: var(--space-xs) var(--space-sm);
    display: flex;
    flex-direction: column;
  }

  .stat-num {
    font-size: 20px;
    font-weight: 500;
    color: var(--text-primary);
  }

  .stat-lbl {
    font-size: 11px;
    color: var(--text-muted);
  }

  .room-activity-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 1fr;
    gap: var(--space-md);
  }

  .activity-column {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .activity-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-md) var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .act-card-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .act-card-head h4 {
    margin: 0;
    font-size: 15px;
    font-weight: 500;
  }

  .head-right {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
  }

  .act-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
    max-height: 280px;
    overflow-y: auto;
  }

  .pending-guest-row, .connected-guest-row, .upload-file-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
  }

  .guest-avatar {
    width: 28px;
    height: 28px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 12px;
  }

  .guest-avatar.connected {
    background: var(--success-subtle);
    color: var(--success);
  }

  .guest-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .guest-meta strong {
    font-size: 12.5px;
  }

  .guest-meta span {
    font-size: 11px;
    color: var(--text-muted);
  }

  .guest-row-actions {
    display: flex;
    gap: var(--space-2xs);
  }

  .file-icon-box {
    font-size: 18px;
  }

  .file-meta-col {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .file-meta-col strong {
    font-size: 12.5px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .file-sub-info {
    font-size: 11px;
    color: var(--text-muted);
  }

  .sha-copy-chip {
    align-self: flex-start;
    background: transparent;
    border: none;
    font-family: var(--font-ui);
    font-size: 10px;
    color: var(--text-muted);
    cursor: pointer;
    padding: 0;
  }

  .sha-copy-chip:hover {
    text-decoration: underline;
    color: var(--accent);
  }

  .upload-status-tag {
    font-size: 10px;
    font-weight: 500;
    padding: var(--space-3xs) var(--space-2xs);
    border-radius: 0;
    text-transform: none;
  }

  .upload-status-tag.completed {
    background: var(--success-subtle);
    color: var(--success);
  }

  .empty-compact {
    font-size: 12px;
    color: var(--text-muted);
    font-style: italic;
    padding: var(--space-xs) 0;
    text-align: center;
  }

  .chip-pulse {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: currentColor;
  }

  .chip-pulse.active {
    box-shadow: none;
  }
</style>
