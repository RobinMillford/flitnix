<script lang="ts">
  import type { main } from '../../wailsjs/go/models'
  import { focusTrap } from '../focusTrap'
  import { formatBytes } from '../utils'

  export let isOpen: boolean = false
  export let loading: boolean = false
  export let preview: main.FilePreviewView | null = null
  export let error: string = ''
  export let canPrev: boolean = false
  export let canNext: boolean = false
  export let onPrev: () => void = () => {}
  export let onNext: () => void = () => {}
  export let onClose: () => void = () => {}

  let zoomed = false

  $: if (!isOpen || preview?.id) {
    zoomed = false
  }

  function handleKeydown(e: KeyboardEvent) {
    if (!isOpen) return
    if (e.key === 'Escape') {
      e.stopPropagation()
      onClose()
    } else if (e.key === 'ArrowLeft' && canPrev) {
      e.preventDefault()
      onPrev()
    } else if (e.key === 'ArrowRight' && canNext) {
      e.preventDefault()
      onNext()
    }
  }
</script>

<svelte:window on:keydown={handleKeydown} />

{#if isOpen}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="preview-backdrop" role="presentation" on:click={onClose}>
    <div
      class="preview-modal"
      role="dialog"
      tabindex="-1"
      aria-modal="true"
      aria-labelledby="preview-modal-title"
      use:focusTrap={{ onEscape: onClose }}
      on:click|stopPropagation
    >
      <header class="preview-header">
        <div class="preview-title-wrap">
          <h3 id="preview-modal-title" title={preview?.name || 'File Preview'}>
            {preview?.name || 'File Preview'}
          </h3>
          {#if preview}
            <span class="preview-meta tabular">
              {formatBytes(preview.size)}, {preview.mimeType || preview.category}
            </span>
          {/if}
        </div>
        <div class="preview-header-actions">
          {#if preview?.category === 'image' && preview?.safePreview}
            <button
              type="button"
              class="button ghost small"
              on:click={() => { zoomed = !zoomed }}
              aria-pressed={zoomed}
            >
              {zoomed ? 'Fit' : 'Zoom'}
            </button>
          {/if}
          {#if canPrev}
            <button type="button" class="button ghost small" on:click={onPrev} aria-label="Previous file">
              ‹ Prev
            </button>
          {/if}
          {#if canNext}
            <button type="button" class="button ghost small" on:click={onNext} aria-label="Next file">
              Next
            </button>
          {/if}
          <button type="button" class="button ghost small" on:click={onClose} aria-label="Close preview">
            Close
          </button>
        </div>
      </header>

      <div class="preview-body">
        {#if loading}
          <div class="preview-fallback">
            <span class="spinner" aria-hidden="true"></span>
            <p>Loading safe preview…</p>
          </div>
        {:else if error}
          <div class="preview-fallback">
            <p class="preview-error">{error}</p>
          </div>
        {:else if !preview || !preview.safePreview}
          <div class="preview-fallback">
            <div class="preview-badge-large">{preview?.category?.toUpperCase() || 'FILE'}</div>
            <p>Inline preview is not available for this file format.</p>
          </div>
        {:else if preview.category === 'image' && preview.previewUrl}
          <div class="preview-image-stage" class:zoomed>
            <img
              src={preview.previewUrl}
              alt={preview.name}
              class="preview-image"
              class:zoomed
            />
          </div>
        {:else if preview.category === 'video' && preview.previewUrl}
          <!-- svelte-ignore a11y_media_has_caption -->
          <video class="preview-media" controls preload="metadata" src={preview.previewUrl}></video>
        {:else if preview.category === 'audio' && preview.previewUrl}
          <div class="preview-audio-wrap">
            <div class="preview-badge-large">AUDIO</div>
            <audio class="preview-audio" controls preload="metadata" src={preview.previewUrl}></audio>
          </div>
        {:else if preview.category === 'pdf' && preview.previewUrl}
          <iframe class="preview-pdf" src={preview.previewUrl} title={preview.name}></iframe>
        {:else if preview.category === 'text'}
          <div class="preview-text-wrap">
            {#if preview.truncated}
              <div class="preview-truncated-note">Showing first 128 KB of text file.</div>
            {/if}
            <pre class="preview-text-pre">{preview.textContent || ''}</pre>
          </div>
        {:else}
          <div class="preview-fallback">
            <p>Preview unavailable.</p>
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .preview-backdrop {
    position: fixed;
    inset: 0;
    background: color-mix(in oklab, var(--color-ink) 78%, transparent);
    backdrop-filter: none;
    display: flex;
    align-items: center;
    justify-content: center;
    z-index: 1200;
    padding: var(--space-md);
  }
  .preview-modal {
    width: min(920px, 95vw);
    max-height: 90vh;
    background: var(--bg-card);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    box-shadow: none;
  }
  .preview-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-sm);
    padding: var(--space-sm) var(--space-md);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }
  .preview-title-wrap {
    min-width: 0;
    flex: 1;
  }
  .preview-title-wrap h3 {
    margin: 0;
    font-size: 1rem;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .preview-meta {
    font-size: 0.78rem;
    color: var(--text-muted);
  }
  .preview-header-actions {
    display: flex;
    align-items: center;
    gap: var(--space-2xs);
  }
  .preview-body {
    flex: 1;
    min-height: 260px;
    max-height: calc(90vh - 76px);
    overflow: auto;
    display: flex;
    align-items: center;
    justify-content: center;
    background: var(--bg-subtle);
    padding: var(--space-md);
  }
  .preview-image-stage {
    width: 100%;
    height: 100%;
    display: flex;
    align-items: center;
    justify-content: center;
    overflow: auto;
  }
  .preview-image {
    max-width: 100%;
    max-height: calc(90vh - 116px);
    object-fit: contain;
    border-radius: 0;
  }
  .preview-image.zoomed {
    max-width: none;
    max-height: none;
    cursor: zoom-out;
  }
  .preview-media {
    max-width: 100%;
    max-height: calc(90vh - 116px);
    border-radius: 0;
    background: var(--color-ink);
  }
  .preview-audio-wrap {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-sm);
    width: 100%;
    max-width: 460px;
    padding: var(--space-lg);
  }
  .preview-audio {
    width: 100%;
  }
  .preview-pdf {
    width: 100%;
    height: min(72vh, 720px);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    background: var(--color-paper);
  }
  .preview-text-wrap {
    width: 100%;
    align-self: stretch;
    display: flex;
    flex-direction: column;
    gap: var(--space-xs);
  }
  .preview-truncated-note {
    font-size: 0.78rem;
    color: var(--text-muted);
    background: var(--bg-card);
    padding: var(--space-2xs) var(--space-xs);
    border-radius: 0;
    border: 1px solid var(--border-subtle);
  }
  .preview-text-pre {
    margin: 0;
    padding: var(--space-sm);
    background: var(--bg-card);
    border: 1px solid var(--border-subtle);
    border-radius: 0;
    font-family: var(--font-ui);
    font-size: 0.84rem;
    line-height: 1.5;
    white-space: pre-wrap;
    word-break: break-word;
    overflow: auto;
    max-height: calc(90vh - 150px);
  }
  .preview-fallback {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: var(--space-xs);
    color: var(--text-muted);
    padding: var(--space-xl) var(--space-md);
    text-align: center;
  }
  .preview-badge-large {
    padding: var(--space-xs) var(--space-md);
    border-radius: 0;
    background: var(--bg-card);
    border: 1px solid var(--border-subtle);
    font-weight: 500;
    font-size: 0.85rem;
    letter-spacing: normal;
  }
  .preview-error {
    color: var(--accent-danger, var(--color-error));
  }
</style>
