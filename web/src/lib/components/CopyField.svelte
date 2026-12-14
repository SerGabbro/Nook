<script lang="ts">
  import CheckIcon from '@lucide/svelte/icons/check';
  import CopyIcon from '@lucide/svelte/icons/copy';

  // A read-only value with a Copy button. Nook is served over plain HTTP on
  // the tailnet, which browsers call an insecure context: there is no
  // navigator.clipboard there. So: try it, fall back to selecting the text
  // and execCommand('copy'), and if that fails too leave the text selected
  // and say which keys to press.
  let { value, label }: { value: string; label: string } = $props();

  let input = $state<HTMLInputElement>();
  let phase = $state<'idle' | 'copied' | 'manual'>('idle');
  let timer: ReturnType<typeof setTimeout> | undefined;

  async function copy() {
    let ok = false;
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(value);
        ok = true;
      }
    } catch {
      // Permission denied or unavailable: fall through.
    }
    if (!ok && input) {
      input.focus();
      input.select();
      try {
        ok = document.execCommand('copy');
      } catch {
        ok = false;
      }
    }
    phase = ok ? 'copied' : 'manual';
    clearTimeout(timer);
    timer = setTimeout(() => (phase = 'idle'), ok ? 2000 : 8000);
  }
</script>

<div class="field">
  <div class="row">
    <input bind:this={input} type="text" readonly {value} aria-label={label} onfocus={(e) => e.currentTarget.select()} />
    <button type="button" onclick={copy}>
      {#if phase === 'copied'}<CheckIcon size={15} />Copied{:else}<CopyIcon size={15} />Copy{/if}
    </button>
  </div>
  <p class="note" role="status">{phase === 'manual' ? 'Press Ctrl+C (⌘C on a Mac) to copy the selected link.' : ''}</p>
</div>

<style>
  .field {
    display: grid;
    gap: var(--space-1);
    min-width: 0;
  }
  .row {
    display: flex;
    min-width: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface-2);
    overflow: hidden;
  }
  .row:focus-within {
    border-color: var(--accent);
  }
  input {
    flex: 1;
    min-width: 0;
    height: 36px;
    padding: 0 var(--space-3);
    border: 0;
    outline: 0;
    background: none;
    font-variant-numeric: tabular-nums;
    text-overflow: ellipsis;
  }
  button {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: var(--space-2);
    padding: 0 var(--space-3);
    border: 0;
    border-left: 1px solid var(--border);
    background: var(--surface);
    font-weight: 550;
    cursor: pointer;
    transition: background var(--transition);
  }
  button:hover {
    background: var(--surface-2);
  }
  .note {
    min-height: 0;
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  .note:empty {
    display: none;
  }
</style>
