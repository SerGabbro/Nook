<script lang="ts">
  import UploadIcon from '@lucide/svelte/icons/upload';
  import { fromDrop, fromInput, hasFiles, type Picked } from '../dropfiles';

  // A box to drop files (or folders) on, which is also a button that opens
  // the file picker.
  let { onfiles, hint = 'or click to choose' }: { onfiles: (files: Picked[]) => void; hint?: string } = $props();

  let input = $state<HTMLInputElement>();
  let over = $state(0);

  async function drop(e: DragEvent) {
    if (!hasFiles(e) || !e.dataTransfer) return;
    e.preventDefault();
    e.stopPropagation();
    over = 0;
    try {
      onfiles((await fromDrop(e.dataTransfer)).files);
    } catch {
      // Unreadable drop: nothing to add.
    }
  }

  function picked() {
    if (!input) return;
    onfiles(fromInput(input));
    input.value = ''; // so picking the same file again fires a change
  }
</script>

<button
  type="button"
  class="zone"
  class:over={over > 0}
  onclick={() => input?.click()}
  ondragenter={(e) => hasFiles(e) && over++}
  ondragleave={(e) => hasFiles(e) && (over = Math.max(0, over - 1))}
  ondragover={(e) => hasFiles(e) && e.preventDefault()}
  ondrop={drop}
>
  <UploadIcon size={20} />
  <strong>Drop files here</strong>
  <span>{hint}</span>
</button>
<input bind:this={input} class="hidden" type="file" multiple tabindex="-1" aria-hidden="true" onchange={picked} />

<style>
  .zone {
    display: grid;
    justify-items: center;
    gap: 2px;
    width: 100%;
    padding: var(--space-5) var(--space-4);
    border: 1px dashed color-mix(in srgb, var(--border) 50%, var(--muted));
    border-radius: var(--radius);
    background: none;
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      border-color var(--transition),
      color var(--transition);
  }
  .zone strong {
    margin-top: var(--space-1);
    color: var(--text);
    font-weight: 550;
  }
  .zone:hover,
  .zone.over {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .hidden {
    display: none;
  }
</style>
