<script lang="ts">
  import { onMount } from 'svelte'
  import type { main } from '../../wailsjs/go/models'
  import {
    QueryTransferHistory,
    ClearTransferHistory,
    DeleteHistoryRecord,
    OpenHistoryFile,
    RevealHistoryFile,
    ReshareHistoryFile,
    GetHistoryPreview
  } from '../../wailsjs/go/main/App.js'
  import { formatBytes, fmtTime } from '../utils'
  import FilePreviewModal from '../components/FilePreviewModal.svelte'

  export let historyRevision: number = 0
  export let handleOpenDownloadFolder: () => void = () => {}
  export let copyTextToClipboard: (text: string) => void = () => {}
  export let onReshared: () => void = () => {}
  export let showToast: (msg: string, type?: any) => void = () => {}

  const PAGE_SIZE = 25

  let searchQuery: string = ''
  let deviceFilter: string = ''
  let dateRange: string = 'all'
  let filterDirection: 'all' | 'incoming' | 'outgoing' | 'batch' | 'peer_outgoing' = 'all'
  let filterStatus: 'all' | 'completed' | 'failed' | 'canceled' = 'all'
  let currentPage: number = 0

  let records: main.HistoryRecordView[] = []
  let totalCount: number = 0
  let stats = {
    totalRecords: 0,
    completedCount: 0,
    failedCount: 0,
    canceledCount: 0,
    totalBytesTransferred: 0,
    incomingBytes: 0,
    outgoingBytes: 0
  }
  let storeSizeBytes: number = 0
  let loading: boolean = false
  let confirmClear: boolean = false
  let actionBusy: Record<string, boolean> = {}
  let failedThumbs: Record<string, boolean> = {}

  let previewOpen = false
  let previewLoading = false
  let previewData: main.FilePreviewView | null = null
  let previewError = ''

  async function handlePreviewFile(item: main.HistoryRecordView): Promise<void> {
    previewOpen = true
    previewLoading = true
    previewError = ''
    previewData = null
    try {
      previewData = await GetHistoryPreview(item.id)
    } catch (err: any) {
      previewError = err?.message || String(err)
    } finally {
      previewLoading = false
    }
  }

  async function loadHistory(): Promise<void> {
    loading = true
    try {
      const res = await QueryTransferHistory({
        query: searchQuery,
        direction: filterDirection,
        status: filterStatus,
        device: deviceFilter,
        dateRange,
        limit: PAGE_SIZE,
        offset: currentPage * PAGE_SIZE
      } as main.HistoryFilterView)
      records = res?.records ?? []
      totalCount = res?.total ?? 0
      if (res?.stats) {
        stats = res.stats
      }
      storeSizeBytes = res?.storeSizeBytes ?? 0
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
    } finally {
      loading = false
    }
  }

  function resetPageAndLoad(): void {
    currentPage = 0
    void loadHistory()
  }

  $: if (historyRevision >= 0) {
    void loadHistory()
  }

  onMount(() => {
    void loadHistory()
  })

  async function handleOpenFile(item: main.HistoryRecordView): Promise<void> {
    actionBusy[item.id] = true
    try {
      await OpenHistoryFile(item.id)
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
      await loadHistory()
    } finally {
      actionBusy[item.id] = false
    }
  }

  async function handleRevealFile(item: main.HistoryRecordView): Promise<void> {
    actionBusy[item.id] = true
    try {
      await RevealHistoryFile(item.id)
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
      await loadHistory()
    } finally {
      actionBusy[item.id] = false
    }
  }

  async function handleReshareFile(item: main.HistoryRecordView): Promise<void> {
    actionBusy[item.id] = true
    try {
      await ReshareHistoryFile(item.id)
      onReshared()
      showToast(`Added "${item.displayName}" to Personal Transfer share queue`, 'success')
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
      await loadHistory()
    } finally {
      actionBusy[item.id] = false
    }
  }

  async function handleDeleteRecord(item: main.HistoryRecordView): Promise<void> {
    actionBusy[item.id] = true
    try {
      await DeleteHistoryRecord(item.id)
      await loadHistory()
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
    } finally {
      actionBusy[item.id] = false
    }
  }

  async function handleClearAll(): Promise<void> {
    try {
      await ClearTransferHistory()
      confirmClear = false
      currentPage = 0
      await loadHistory()
      showToast('Transfer history cleared (files on disk untouched)', 'info')
    } catch (err: any) {
      showToast(err?.message || String(err), 'error')
    }
  }

  $: totalPages = Math.max(1, Math.ceil(totalCount / PAGE_SIZE))
</script>

<div class="history-view-container">
  <!-- Summary Stats Strip -->
  <div class="history-stats-grid tabular">
    <div class="stat-pill">
      <span class="stat-label">Total Transfers</span>
      <strong>{stats.totalRecords}</strong>
    </div>
    <div class="stat-pill">
      <span class="stat-label">Completed</span>
      <strong class="stat-ok">{stats.completedCount}</strong>
    </div>
    <div class="stat-pill">
      <span class="stat-label">Failed / Canceled</span>
      <strong>{stats.failedCount + stats.canceledCount}</strong>
    </div>
    <div class="stat-pill">
      <span class="stat-label">Data Transferred</span>
      <strong>{formatBytes(stats.totalBytesTransferred)}</strong>
    </div>
  </div>

  <!-- Controls Card -->
  <div class="history-controls-card">
    <div class="search-actions-row">
      <div class="search-box">
        <svg class="search-icon" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
          <circle cx="11" cy="11" r="8"/>
          <line x1="21" y1="21" x2="16.65" y2="16.65"/>
        </svg>
        <input
          type="text"
          class="search-input"
          placeholder="Search files, device name, or SHA-256…"
          bind:value={searchQuery}
          on:input={resetPageAndLoad}
        />
        {#if searchQuery}
          <button type="button" class="clear-search-btn" on:click={() => { searchQuery = ''; resetPageAndLoad() }}>×</button>
        {/if}
      </div>

      <input
        type="text"
        class="device-filter-input"
        placeholder="Device filter…"
        aria-label="Filter by device name"
        bind:value={deviceFilter}
        on:input={resetPageAndLoad}
      />

      <div class="open-folder-wrap" style="display: flex; gap: var(--space-xs); flex-wrap: wrap;">
        <button type="button" class="button secondary small" on:click={handleOpenDownloadFolder}>
          F Open Receive Folder
        </button>
        {#if confirmClear}
          <button type="button" class="button danger small" on:click={handleClearAll}>
            Confirm Clear All
          </button>
          <button type="button" class="button ghost small" on:click={() => { confirmClear = false }}>
            Cancel
          </button>
        {:else if stats.totalRecords > 0}
          <button type="button" class="button ghost small" on:click={() => { confirmClear = true }}>
            Clear History
          </button>
        {/if}
      </div>
    </div>

    <!-- Direction, Date Range & Status Filters -->
    <div class="filters-row">
      <div class="chip-group">
        <button type="button" class="filter-chip" class:active={filterDirection === 'all'} on:click={() => { filterDirection = 'all'; resetPageAndLoad() }}>
          All ({stats.totalRecords})
        </button>
        <button type="button" class="filter-chip" class:active={filterDirection === 'incoming'} on:click={() => { filterDirection = 'incoming'; resetPageAndLoad() }}>
          P Incoming
        </button>
        <button type="button" class="filter-chip" class:active={filterDirection === 'batch'} on:click={() => { filterDirection = 'batch'; resetPageAndLoad() }}>
          B Batches
        </button>
        <button type="button" class="filter-chip" class:active={filterDirection === 'outgoing'} on:click={() => { filterDirection = 'outgoing'; resetPageAndLoad() }}>
          Sent to Phone
        </button>
        <button type="button" class="filter-chip" class:active={filterDirection === 'peer_outgoing'} on:click={() => { filterDirection = 'peer_outgoing'; resetPageAndLoad() }}>
          C Computer Sharing
        </button>
      </div>

      <div class="status-select-wrap">
        <label for="date-filter">Period:</label>
        <select id="date-filter" class="text-input compact" bind:value={dateRange} on:change={resetPageAndLoad}>
          <option value="all">All Time</option>
          <option value="24h">Last 24 Hours</option>
          <option value="7d">Last 7 Days</option>
          <option value="30d">Last 30 Days</option>
        </select>

        <label for="status-filter">Status:</label>
        <select id="status-filter" class="text-input compact" bind:value={filterStatus} on:change={resetPageAndLoad}>
          <option value="all">All Statuses</option>
          <option value="completed">Completed</option>
          <option value="failed">Failed</option>
          <option value="canceled">Canceled / Declined</option>
        </select>
      </div>
    </div>
  </div>

  <!-- Items List Card -->
  <div class="history-list-card">
    <div class="list-header-row" style="display: flex; justify-content: space-between; align-items: center;">
      <h3>Transfer History ({totalCount})</h3>
      {#if storeSizeBytes > 0}
        <span class="detail-item tabular">History index: {formatBytes(storeSizeBytes)}</span>
      {/if}
    </div>

    <div class="items-flow">
      {#each records as item (item.id)}
        <div class="history-record-row">
          {#if item.thumbSupported && item.canOpen && !failedThumbs[item.id]}
            <button
              type="button"
              class="history-thumb-btn"
              on:click={() => handlePreviewFile(item)}
              title="Preview {item.displayName}"
              aria-label="Preview {item.displayName}"
            >
              <img
                src="/local-preview/history/{item.id}/thumb"
                alt={item.displayName}
                class="history-thumb-img"
                loading="eager" fetchpriority="high"
                on:error={() => { failedThumbs = { ...failedThumbs, [item.id]: true } }}
              />
            </button>
          {:else}
            <div class="record-direction-icon" class:incoming={item.direction === 'incoming'} class:batch={item.direction === 'batch'}>
              {#if item.direction === 'incoming'}
                P
              {:else if item.direction === 'batch'}
                B
              {:else if item.direction === 'peer_outgoing'}
                C
              {/if}
            </div>
          {/if}

          <div class="record-info-col">
            <div class="name-status-row">
              <strong class="record-title" title={item.displayName}>{item.displayName}</strong>
              <span class="status-badge {item.status}">{item.status}</span>
              {#if item.deviceName}
                <span class="device-pill">{item.deviceName}</span>
              {/if}
            </div>

            <div class="record-details-row">
              <span class="detail-item tabular">{formatBytes(item.transferred || item.size)} of {formatBytes(item.size)}</span>
              <span class="detail-sep" aria-hidden="true"></span>
              <span class="detail-item tabular">{fmtTime(item.timestamp)}</span>
              {#if item.itemCount > 1}
                <span class="detail-sep" aria-hidden="true"></span>
                <span class="detail-item tabular">{item.itemCount} items</span>
              {/if}
              {#if item.error}
                <span class="detail-sep" aria-hidden="true"></span>
                <span class="detail-error">{item.error}</span>
              {/if}
            </div>

            {#if item.sha256}
              <div class="sha-box">
                <button
                  type="button"
                  class="sha-btn tabular"
                  on:click={() => { copyTextToClipboard(item.sha256 || ''); showToast('Copied SHA-256', 'info'); }}
                  title="Click to copy SHA-256 hash"
                >
                  SHA256: {item.sha256.slice(0, 16)}…
                </button>
              </div>
            {/if}
          </div>

          <div class="record-actions-col">
            {#if item.canOpen && item.previewSupported}
              <button type="button" class="button ghost small" disabled={actionBusy[item.id]} on:click={() => handlePreviewFile(item)}>
                Preview
              </button>
            {/if}
            {#if item.canOpen}
              <button type="button" class="button secondary small" disabled={actionBusy[item.id]} on:click={() => handleOpenFile(item)}>
                Open
              </button>
            {/if}
            {#if item.canReveal}
              <button type="button" class="button ghost small" disabled={actionBusy[item.id]} on:click={() => handleRevealFile(item)}>
                Reveal
              </button>
            {/if}
            {#if item.canReshare}
              <button type="button" class="button ghost small" disabled={actionBusy[item.id]} on:click={() => handleReshareFile(item)}>
                Reshare
              </button>
            {/if}
            <button type="button" class="button ghost small" title="Remove entry from history" disabled={actionBusy[item.id]} on:click={() => handleDeleteRecord(item)}>
              ×
            </button>
          </div>
        </div>
      {:else}
        <div class="empty-history-box">
          
          <h4>{loading ? 'Loading history…' : 'No transfer records found'}</h4>
          <p>
            {#if searchQuery || deviceFilter || filterDirection !== 'all' || filterStatus !== 'all' || dateRange !== 'all'}
              No transfers match your current filters.
            {:else}
              Completed, failed, and canceled transfers are saved across restarts so you can inspect, reveal, and reshare files anytime.
            {/if}
          </p>
        </div>
      {/each}
    </div>

    {#if totalCount > PAGE_SIZE}
      <div class="pagination-row">
        <button
          type="button"
          class="button secondary small"
          disabled={currentPage === 0 || loading}
          on:click={() => { currentPage = Math.max(0, currentPage - 1); void loadHistory() }}
        >
          ← Previous
        </button>
        <span class="detail-item tabular">Page {currentPage + 1} of {totalPages}</span>
        <button
          type="button"
          class="button secondary small"
          disabled={(currentPage + 1) >= totalPages || loading}
          on:click={() => { currentPage += 1; void loadHistory() }}
        >
          Next
        </button>
      </div>
    {/if}
  </div>
</div>

<FilePreviewModal
  isOpen={previewOpen}
  loading={previewLoading}
  preview={previewData}
  error={previewError}
  onClose={() => { previewOpen = false }}
/>

<style>
  .history-view-container {
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
    width: 100%;
  }

  .history-stats-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
    gap: var(--space-xs);
  }

  .stat-pill {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-sm) var(--space-sm);
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .stat-label {
    font-size: 11.5px;
    color: var(--text-muted);
  }

  .stat-pill strong {
    font-size: 18px;
    color: var(--text-primary);
  }

  .stat-pill strong.stat-ok {
    color: var(--success);
  }

  .history-controls-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-md);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .search-actions-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: var(--space-sm);
    flex-wrap: wrap;
  }

  .search-box {
    flex: 1;
    min-width: min(240px, 100%);
    position: relative;
    display: flex;
    align-items: center;
  }

  .device-filter-input {
    min-width: 150px;
    flex: 0 1 220px;
    width: auto;
    padding: var(--space-xs) var(--space-sm);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    font-size: 13px;
    color: var(--text-primary);
  }

  .search-icon {
    position: absolute;
    left: 12px;
    color: var(--text-muted);
    pointer-events: none;
  }

  .search-input {
    width: 100%;
    padding: var(--space-xs) var(--space-xl);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    font-size: 13px;
    color: var(--text-primary);
  }

  .search-input:focus {
    outline: 2px solid var(--accent);
    background: var(--bg-surface);
  }

  .clear-search-btn {
    position: absolute;
    right: 10px;
    background: transparent;
    border: none;
    font-size: 16px;
    color: var(--text-muted);
    cursor: pointer;
  }

  .filters-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: var(--space-sm);
    flex-wrap: wrap;
  }

  .chip-group {
    display: flex;
    gap: var(--space-xs);
    flex-wrap: wrap;
  }

  .filter-chip {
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

  .filter-chip:hover {
    border-color: var(--accent);
  }

  .filter-chip.active {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-text);
  }

  .status-select-wrap {
    display: flex;
    align-items: center;
    gap: var(--space-xs) var(--space-sm);
    font-size: 12.5px;
    color: var(--text-secondary);
    flex-wrap: wrap;
  }

  .status-select-wrap label {
    flex: 0 0 auto;
  }

  /* Keep both selects on one line beside their labels; full-width inputs here
     used to stack the filter block four rows deep. */
  .status-select-wrap .text-input {
    width: auto;
    flex: 0 1 135px;
    min-width: 135px;
  }

  .history-list-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    padding: var(--space-md) var(--space-lg);
    display: flex;
    flex-direction: column;
    gap: var(--space-sm);
  }

  .list-header-row h3 {
    margin: 0;
    font-size: 16px;
    font-weight: 500;
  }

  .items-flow {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .history-record-row {
    display: flex;
    align-items: center;
    gap: var(--space-sm);
    padding: var(--space-sm) var(--space-md);
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    flex-wrap: wrap;
  }

  .history-record-row:hover {
    border-color: var(--accent-border);
  }

  .record-direction-icon {
    width: 36px;
    height: 36px;
    border-radius: 50%;
    background: var(--accent-subtle);
    color: var(--accent);
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 16px;
    font-weight: 500;
  }

  .record-direction-icon.incoming {
    background: var(--success-subtle);
    color: var(--success);
  }

  .record-direction-icon.batch {
    background: var(--warning-subtle);
    color: var(--warning);
  }

  .record-info-col {
    flex: 1;
    min-width: 220px;
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .name-status-row {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    flex-wrap: wrap;
  }

  .record-title {
    font-size: 13.5px;
    color: var(--text-primary);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    max-width: 400px;
  }

  .device-pill {
    font-size: 11px;
    padding: 1px var(--space-xs);
    border-radius: 0;
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    color: var(--text-secondary);
  }

  .status-badge {
    font-size: 10px;
    font-weight: 500;
    padding: 1px var(--space-2xs);
    border-radius: 0;
    text-transform: none;
  }

  .status-badge.completed {
    background: var(--success-subtle);
    color: var(--success);
  }

  .status-badge.failed {
    background: var(--danger-subtle);
    color: var(--danger);
  }

  .status-badge.canceled, .status-badge.rejected, .status-badge.discarded {
    background: var(--bg-surface-secondary);
    color: var(--text-muted);
  }

  .record-details-row {
    display: flex;
    align-items: center;
    gap: var(--space-2xs);
    font-size: 12px;
    color: var(--text-secondary);
    flex-wrap: wrap;
  }

  .detail-sep {
    color: var(--text-muted);
  }

  .detail-error {
    color: var(--danger);
  }

  .sha-box {
    margin-top: var(--space-3xs);
  }

  .sha-btn {
    background: transparent;
    border: none;
    font-family: var(--font-ui);
    font-size: 10.5px;
    color: var(--text-muted);
    cursor: pointer;
    padding: 0;
  }

  .sha-btn:hover {
    color: var(--accent);
    text-decoration: underline;
  }

  .record-actions-col {
    display: flex;
    gap: var(--space-2xs);
    flex-wrap: wrap;
  }

  .pagination-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding-top: var(--space-xs);
    border-top: 1px solid var(--border-subtle);
  }

  .empty-history-box {
    padding: var(--space-lg) 0;
    text-align: left;
    display: block;
    border-top: var(--rule-hair) solid var(--color-rule);
  }

  .empty-icon {
    font-size: 32px;
  }

  .empty-history-box h4 {
    margin: 0;
    font-size: 15px;
  }

  .empty-history-box p {
    margin: 0;
    font-size: 12.5px;
    color: var(--text-muted);
    max-width: 440px;
  }

  .history-thumb-btn {
    width: 44px;
    height: 44px;
    padding: 0;
    border-radius: 0;
    border: 1px solid var(--border-subtle);
    background: var(--bg-surface-elevated);
    overflow: hidden;
    cursor: pointer;
    flex-shrink: 0;
  }

  .history-thumb-img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }
</style>
