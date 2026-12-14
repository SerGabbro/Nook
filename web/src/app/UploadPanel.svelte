<script lang="ts">
  import CheckIcon from '@lucide/svelte/icons/check';
  import ChevronIcon from '@lucide/svelte/icons/chevron-down';
  import XIcon from '@lucide/svelte/icons/x';
  import { formatBytes } from '../lib/format';
  import { activeUploads, cancelUpload, clearFinished, replaceExisting, uploads, type UploadItem } from '../lib/uploads.svelte';

  let collapsed = $state(false);

  const active = $derived(activeUploads());
  const conflicts = $derived(uploads.items.filter((i) => i.status === 'conflict').length);
  const failed = $derived(uploads.items.filter((i) => i.status === 'error').length);
  const done = $derived(uploads.items.filter((i) => i.status === 'done').length);
  const title = $derived.by(() => {
    if (active > 0) return `Uploading ${active} ${active === 1 ? 'file' : 'files'}`;
    if (conflicts > 0) return `${conflicts} ${conflicts === 1 ? 'file needs' : 'files need'} a decision`;
    if (failed > 0) return `${failed} ${failed === 1 ? 'upload' : 'uploads'} failed`;
    return `${done} ${done === 1 ? 'upload' : 'uploads'} complete`;
  });

  function statusText(i: UploadItem): string {
    switch (i.status) {
      case 'queued':
        return 'Waiting';
      case 'uploading':
        return `${formatBytes(i.sent)} of ${formatBytes(i.size)}`;
      case 'done':
        return formatBytes(i.size);
      case 'canceled':
        return 'Canceled';
      default:
        return i.error;
    }
  }
</script>

{#if uploads.items.length > 0}
  <section class="panel" aria-label="Uploads">
    <header>
      <strong>{title}</strong>
      <button type="button" class="icon" aria-label={collapsed ? 'Show uploads' : 'Hide uploads'} aria-expanded={!collapsed} onclick={() => (collapsed = !collapsed)}>
        <span class="chevron" class:flipped={collapsed}><ChevronIcon size={16} /></span>
      </button>
      {#if active === 0 && conflicts === 0}
        <button type="button" class="icon" aria-label="Close" onclick={clearFinished}><XIcon size={16} /></button>
      {/if}
    </header>
    {#if !collapsed}
      <ul>
        <!-- Newest first: what was just added, or needs a decision, is in view. -->
        {#each uploads.items.toReversed() as item (item.id)}
          <li>
            <div class="line">
              <span class="name" title={item.path}>{item.name}</span>
              {#if item.status === 'done'}
                <span class="ok" aria-label="Uploaded"><CheckIcon size={15} /></span>
              {:else if item.status === 'queued' || item.status === 'uploading'}
                <button type="button" class="icon small" aria-label="Cancel upload of {item.name}" onclick={() => cancelUpload(item)}>
                  <XIcon size={14} />
                </button>
              {/if}
            </div>
            {#if item.status === 'uploading' || item.status === 'queued'}
              <progress max={item.size || 1} value={item.status === 'queued' ? 0 : item.size ? item.sent : 1}></progress>
            {/if}
            <div class="line">
              <span class="status tabular" class:bad={item.status === 'error' || item.status === 'conflict'}>{statusText(item)}</span>
              {#if item.status === 'conflict'}
                <span class="choices">
                  <button type="button" class="link" onclick={() => replaceExisting(item)}>Replace</button>
                  <button type="button" class="link" onclick={() => cancelUpload(item)}>Skip</button>
                </span>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

<style>
  .panel {
    position: fixed;
    right: var(--space-6);
    bottom: var(--space-6);
    z-index: 30;
    width: 340px;
    max-width: calc(100vw - 2 * var(--space-4));
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-float);
    overflow: hidden;
  }
  header {
    display: flex;
    align-items: center;
    gap: var(--space-1);
    padding: var(--space-2) var(--space-2) var(--space-2) var(--space-4);
  }
  header strong {
    flex: 1;
    font-weight: 600;
  }
  ul {
    max-height: 280px;
    margin: 0;
    padding: 0;
    border-top: 1px solid var(--border);
    list-style: none;
    overflow-y: auto;
  }
  li {
    display: grid;
    gap: 4px;
    padding: var(--space-2) var(--space-4);
  }
  li + li {
    border-top: 1px solid var(--border);
  }
  .line {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-2);
    min-height: 20px;
  }
  .name {
    overflow: hidden;
    font-weight: 500;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .status {
    color: var(--muted);
    font-size: 12px;
  }
  .status.bad {
    color: var(--danger);
  }
  .ok {
    display: grid;
    color: var(--success);
  }
  .choices {
    display: flex;
    gap: var(--space-3);
    flex: none;
  }
  button {
    border: 0;
    background: none;
    color: inherit;
    cursor: pointer;
  }
  .icon {
    display: grid;
    place-items: center;
    width: 28px;
    height: 28px;
    padding: 0;
    border-radius: var(--radius-s);
    color: var(--muted);
  }
  .icon.small {
    width: 20px;
    height: 20px;
  }
  .icon:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .chevron {
    display: grid;
    transition: transform var(--transition);
  }
  .chevron.flipped {
    transform: rotate(180deg);
  }
  .link {
    padding: 0;
    color: var(--accent);
    font-size: 12px;
    font-weight: 600;
  }
  progress {
    width: 100%;
    height: 4px;
    border: 0;
    border-radius: 2px;
    background: var(--surface-2);
    appearance: none;
    overflow: hidden;
  }
  progress::-webkit-progress-bar {
    background: var(--surface-2);
  }
  progress::-webkit-progress-value {
    background: var(--accent);
    transition: width var(--transition);
  }
  progress::-moz-progress-bar {
    background: var(--accent);
  }
  @media (max-width: 767px) {
    .panel {
      right: var(--space-4);
      bottom: calc(136px + env(safe-area-inset-bottom));
    }
  }
</style>
