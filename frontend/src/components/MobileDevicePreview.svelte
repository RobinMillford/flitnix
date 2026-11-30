<script lang="ts">
  import type { guest } from '../../wailsjs/go/models'

  export let title: string = 'Classroom Assignment'
  export let description: string = 'Submit your assignment files. Provide your student ID and notes.'
  export let fields: guest.FormField[] = []
  export let durationMinutes: number = 60
</script>

<div class="phone-frame">
  <div class="phone-speaker"></div>
  <div class="phone-screen">
<!-- Mobile Page Content -->
    <div class="mobile-content">
      <div class="mobile-header">
        <div class="mobile-logo-badge">Flitnix Drop</div>
        <div class="mobile-timer-chip">{durationMinutes}m left</div>
      </div>

      <div class="mobile-room-card">
        <h4 class="mobile-room-title">{title || 'Guest Drop Box'}</h4>
        <p class="mobile-room-desc">{description || 'Upload files directly to this computer.'}</p>
      </div>

      <!-- Guest Form Preview -->
      <div class="mobile-form-preview">
        {#each (fields || []) as f (f.id || f.label)}
          <div class="mobile-input-group">
            <span class="mobile-label">
              {f.label} {#if f.required}<span class="req">*</span>{/if}
            </span>
            {#if f.type === 'textarea'}
              <div class="mobile-dummy-textarea">Enter {f.label.toLowerCase()}…</div>
            {:else}
              <div class="mobile-dummy-input">Enter {f.label.toLowerCase()}…</div>
            {/if}
          </div>
        {:else}
          <div class="mobile-input-group">
            <span class="mobile-label">Your Name <span class="req">*</span></span>
            <div class="mobile-dummy-input">Enter your name…</div>
          </div>
        {/each}

        <!-- Upload Target Preview -->
        <div class="mobile-drop-target">
          <div class="mobile-upload-icon">F</div>
          <span class="mobile-upload-prompt">Tap to choose files</span>
          <span class="mobile-upload-sub">Photos, PDFs, documents up to 5 GB</span>
        </div>

        <button type="button" class="mobile-submit-btn" disabled>
          Submit & Upload Files
        </button>
      </div>
    </div>
  </div>
</div>

<style>
  .phone-frame {
    width: 290px;
    height: 520px;
    background: var(--bg-surface-secondary);
    border: 10px solid var(--border-strong);
    border-radius: 0;
    box-shadow: none;
    position: relative;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    margin: 0 auto;
  }

  .phone-speaker {
    width: 60px;
    height: 5px;
    background: var(--border-base);
    border-radius: 0;
    position: absolute;
    top: 6px;
    left: 50%;
    transform: translateX(-50%);
    z-index: 10;
  }

  .phone-screen {
    flex: 1;
    background: var(--bg-surface);
    color: var(--text-primary);
    display: flex;
    flex-direction: column;
    overflow: hidden;
    font-family: var(--font-ui);
  }

  .mobile-content {
    flex: 1;
    padding: var(--space-sm) var(--space-sm);
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .mobile-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .mobile-logo-badge {
    font-size: 10px;
    font-weight: 500;
    color: var(--accent);
    background: var(--accent-subtle);
    padding: var(--space-3xs) var(--space-2xs);
    border-radius: 0;
  }

  .mobile-timer-chip {
    font-size: 9.5px;
    font-weight: 500;
    color: var(--success);
    background: var(--success-subtle);
    padding: var(--space-3xs) var(--space-2xs);
    border-radius: 0;
  }

  .mobile-room-card {
    background: var(--bg-surface-elevated);
    border: 1px solid var(--border-base);
    border-radius: 0;
    padding: var(--space-xs);
  }

  .mobile-room-title {
    margin: 0 0 var(--space-2xs);
    font-size: 13px;
    font-weight: 500;
    color: var(--text-primary);
    line-height: 1.3;
  }

  .mobile-room-desc {
    margin: 0;
    font-size: 10px;
    color: var(--text-secondary);
    line-height: 1.35;
  }

  .mobile-form-preview {
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }

  .mobile-input-group {
    display: flex;
    flex-direction: column;
    gap: var(--space-3xs);
  }

  .mobile-label {
    font-size: 10px;
    font-weight: 500;
    color: var(--text-secondary);
  }

  .req {
    color: var(--danger);
  }

  .mobile-dummy-input {
    background: var(--bg-surface-input);
    border: 1px solid var(--border-input);
    border-radius: 0;
    padding: var(--space-2xs) var(--space-xs);
    font-size: 10px;
    color: var(--text-placeholder);
  }

  .mobile-dummy-textarea {
    background: var(--bg-surface-input);
    border: 1px solid var(--border-input);
    border-radius: 0;
    padding: var(--space-2xs) var(--space-xs);
    font-size: 10px;
    color: var(--text-placeholder);
    height: 38px;
  }

  .mobile-drop-target {
    border: 1.5px dashed var(--accent-border);
    background: var(--accent-subtle);
    border-radius: 0;
    padding: var(--space-sm) var(--space-xs);
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: var(--space-3xs);
  }

  .mobile-upload-icon {
    font-size: 16px;
  }

  .mobile-upload-prompt {
    font-size: 10.5px;
    font-weight: 500;
    color: var(--accent);
  }

  .mobile-upload-sub {
    font-size: 8.5px;
    color: var(--text-muted);
  }

  .mobile-submit-btn {
    background: var(--accent);
    color: var(--accent-text);
    border: none;
    border-radius: 0;
    padding: var(--space-xs);
    font-size: 11px;
    font-weight: 500;
    cursor: default;
    opacity: 0.85;
  }
</style>
