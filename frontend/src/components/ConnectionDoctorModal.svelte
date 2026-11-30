<script lang="ts">
  import { focusTrap } from '../focusTrap'
  import type { doctor } from '../../wailsjs/go/models'
  import { RunConnectionDiagnostics } from '../../wailsjs/go/main/App'

  export let isOpen: boolean = false
  export let report: doctor.DiagnosticReport | null = null
  export let onClose: () => void = () => {}
  export let onRegenerateQR: () => void = () => {}
  export let onAction: (actionId: string) => void = () => {}

  let loading: boolean = false
  let errorMsg: string = ''
  let copiedItemId: string = ''

  async function copyCommand(itemId: string, cmd: string) {
    if (!cmd) return
    try {
      await navigator.clipboard.writeText(cmd)
      copiedItemId = itemId
      setTimeout(() => {
        if (copiedItemId === itemId) copiedItemId = ''
      }, 1800)
    } catch {
      // Fallback ignored if clipboard is restricted
    }
  }

  export async function runDiagnostics() {
    loading = true
    errorMsg = ''
    try {
      report = await RunConnectionDiagnostics()
    } catch (err: any) {
      errorMsg = err?.message || String(err)
    } finally {
      loading = false
    }
  }

  function handleKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.stopPropagation()
      onClose()
    }
  }
</script>

<svelte:window on:keydown={handleKeydown} />

{#if isOpen}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="modal-backdrop" role="presentation" on:click={onClose} on:keydown={(e) => { if (e.key === 'Escape') onClose(); }}>
    <div
      class="modal-card doctor-modal"
      role="dialog"
      tabindex="-1"
      aria-modal="true"
      aria-labelledby="doctor-title"
      use:focusTrap={{ onEscape: onClose }}
      on:click|stopPropagation
    >
      <div class="doctor-header">
        <div class="doctor-title-group">
          <div class="doctor-badge {report?.overallStatus?.toLowerCase() || 'pass'}">
            {#if report?.overallStatus === 'FAIL'}
              ×
            {:else if report?.overallStatus === 'WARNING'}
              !
            {:else}
              
            {/if}
          </div>
          <div>
            <h3 id="doctor-title">Connection Doctor</h3>
            <p>8-point network, socket &amp; firewall diagnostics</p>
          </div>
        </div>
        <button type="button" class="close-btn" on:click={onClose} aria-label="Close dialog">×</button>
      </div>

      <div class="doctor-content">
        {#if errorMsg}
          <div class="doctor-error-banner">
            <span>!</span>
            <span>{errorMsg}</span>
          </div>
        {/if}

        <div class="doctor-status-banner {report?.overallStatus?.toLowerCase() || 'pass'}">
          <div class="status-summary">
            <strong>System Status: {report?.overallStatus || 'READY'}</strong>
            <p>
              {#if report?.overallStatus === 'FAIL'}
                Critical network issues detected. Transfers may not be reachable.
              {:else if report?.overallStatus === 'WARNING'}
                Warnings detected. Check interface binding or Wi-Fi isolation.
              {:else}
                All network diagnostics passed. Flitnix is ready for high-speed local transfer.
              {/if}
            </p>
          </div>
          <button
            type="button"
            class="button ghost small"
            on:click={runDiagnostics}
            disabled={loading}
          >
            {loading ? 'Testing…' : '↻ Re-test'}
          </button>
        </div>

        <div class="diagnostic-list">
          {#each (report?.items || []) as item (item.id)}
            <div class="diagnostic-row {item.status?.toLowerCase()}">
              <div class="diag-icon-cell">
                {#if item.status === 'PASS'}
                  <span class="icon-pass"></span>
                {:else if item.status === 'WARNING'}
                  <span class="icon-warn">!</span>
                {:else}
                  <span class="icon-fail">×</span>
                {/if}
              </div>
              <div class="diag-info">
                <div class="diag-title-row">
                  <span class="diag-title">
                    {item.title}
                    {#if item.affectedPort}
                      <span class="diag-port-badge tabular">TCP :{item.affectedPort}</span>
                    {/if}
                  </span>
                  <span class="diag-tag {item.status?.toLowerCase()}">{item.status}</span>
                </div>
                <div class="diag-message">{item.message}</div>
                {#if item.remediation}
                  <div class="diag-remediation">
                    <strong>Suggestion:</strong> {item.remediation}
                  </div>
                {/if}
                {#if item.command}
                  <div class="diag-command-box">
                    <code>{item.command}</code>
                    <button
                      type="button"
                      class="button ghost small"
                      on:click={() => copyCommand(item.id, item.command || '')}
                    >
                      {copiedItemId === item.id ? 'Copied' : 'Copy Command'}
                    </button>
                  </div>
                {/if}
                {#if item.actionId && item.actionLabel}
                  <div style="margin-top: var(--space-xs);">
                    <button
                      type="button"
                      class="button secondary small"
                      on:click={() => { onAction(item.actionId || ''); onClose(); }}
                    >
                      {item.actionLabel}
                    </button>
                  </div>
                {/if}
              </div>
            </div>
          {:else}
            <div class="empty">No diagnostic items recorded. Click Re-test to run checks.</div>
          {/each}
        </div>
      </div>

      <div class="doctor-footer">
        <button
          type="button"
          class="button secondary small"
          on:click={() => { onRegenerateQR(); onClose(); }}
        >
          Regenerate QR Code
        </button>
        <button type="button" class="button primary small" on:click={onClose}>
          Done
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    background: var(--bg-backdrop);
    backdrop-filter: none;
    display: flex;
    align-items: center;
    justify-content: center;
    z-index: 999;
    padding: var(--space-md);
    animation: fadeIn 150ms ease;
  }

  .doctor-modal {
    background: var(--bg-modal);
    color: var(--text-primary);
    border: 1px solid var(--border-base);
    border-radius: 0;
    box-shadow: none;
    width: 100%;
    max-width: 620px;
    max-height: 85vh;
    display: flex;
    flex-direction: column;
    animation: scaleIn 150ms ease;
  }

  .doctor-header {
    padding: var(--space-md) var(--space-lg);
    border-bottom: 1px solid var(--border-base);
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .doctor-title-group {
    display: flex;
    align-items: center;
    gap: var(--space-sm);
  }

  .doctor-badge {
    width: 38px;
    height: 38px;
    border-radius: 50%;
    display: flex;
    align-items: center;
    justify-content: center;
    font-size: 16px;
    font-weight: 500;
  }

  .doctor-badge.pass {
    background: var(--success-subtle);
    color: var(--success);
  }

  .doctor-badge.warning {
    background: var(--warning-subtle);
    color: var(--warning);
  }

  .doctor-badge.fail {
    background: var(--danger-subtle);
    color: var(--danger);
  }

  .doctor-title-group h3 {
    margin: 0;
    font-size: 18px;
    font-weight: 500;
  }

  .doctor-title-group p {
    margin: var(--space-3xs) 0 0;
    font-size: 12.5px;
    color: var(--text-secondary);
  }

  .close-btn {
    background: transparent;
    border: none;
    font-size: 24px;
    color: var(--text-secondary);
    cursor: pointer;
    line-height: 1;
    padding: var(--space-2xs);
    border-radius: 0;
  }

  .close-btn:hover {
    color: var(--text-primary);
    background: var(--bg-surface-elevated);
  }

  .doctor-content {
    padding: var(--space-md) var(--space-lg);
    overflow-y: auto;
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: var(--space-md);
  }

  .doctor-status-banner {
    padding: var(--space-sm) var(--space-md);
    border-radius: 0;
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: var(--space-md);
    border: 1px solid transparent;
  }

  .doctor-status-banner.pass {
    background: var(--success-subtle);
    border-color: var(--success-border);
  }

  .doctor-status-banner.warning {
    background: var(--warning-subtle);
    border-color: var(--warning-border);
  }

  .doctor-status-banner.fail {
    background: var(--danger-subtle);
    border-color: var(--danger-border);
  }

  .status-summary strong {
    font-size: 13.5px;
    display: block;
    margin-bottom: var(--space-3xs);
  }

  .status-summary p {
    margin: 0;
    font-size: 12.5px;
    color: var(--text-secondary);
  }

  .diagnostic-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .diagnostic-row {
    display: flex;
    gap: var(--space-sm);
    padding: var(--space-sm) var(--space-sm);
    border-radius: 0;
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-subtle);
  }

  .diag-icon-cell {
    padding-top: var(--space-3xs);
  }

  .icon-pass { color: var(--success); font-weight: 500; }
  .icon-warn { color: var(--warning); font-weight: 500; }
  .icon-fail { color: var(--danger); font-weight: 500; }

  .diag-info {
    flex: 1;
    min-width: 0;
  }

  .diag-title-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: var(--space-2xs);
  }

  .diag-title {
    font-size: 13px;
    font-weight: 500;
  }

  .diag-tag {
    font-size: 10.5px;
    font-weight: 500;
    padding: 1px var(--space-2xs);
    border-radius: 0;
    text-transform: none;
  }

  .diag-tag.pass {
    background: var(--success-subtle);
    color: var(--success);
  }

  .diag-tag.warning {
    background: var(--warning-subtle);
    color: var(--warning);
  }

  .diag-tag.fail {
    background: var(--danger-subtle);
    color: var(--danger);
  }

  .diag-message {
    font-size: 12px;
    color: var(--text-secondary);
    line-height: 1.4;
  }

  .diag-remediation {
    margin-top: var(--space-2xs);
    font-size: 11.5px;
    color: var(--accent);
    background: var(--accent-subtle);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
  }

  .diag-port-badge {
    margin-left: var(--space-2xs);
    font-size: 10.5px;
    font-weight: 500;
    padding: 1px var(--space-2xs);
    border-radius: 0;
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
    color: var(--text-secondary);
  }

  .diag-command-box {
    margin-top: var(--space-2xs);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-xs);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    background: var(--bg-surface);
    border: 1px solid var(--border-base);
  }

  .diag-command-box code {
    font-size: 11px;
    word-break: break-all;
    color: var(--text-primary);
  }

  .doctor-footer {
    padding: var(--space-md) var(--space-lg);
    border-top: 1px solid var(--border-base);
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  @keyframes fadeIn {
    from { opacity: 0; }
    to { opacity: 1; }
  }

  @keyframes scaleIn {
    from { transform: scale(0.97); opacity: 0; }
    to { transform: scale(1); opacity: 1; }
  }

  @media (prefers-reduced-motion: reduce) {
    .modal-backdrop, .doctor-modal {
      animation: none !important;
    }
  }
</style>
