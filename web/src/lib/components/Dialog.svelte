<script lang="ts">
  import XIcon from '@lucide/svelte/icons/x';
  import type { Snippet } from 'svelte';

  // A modal on the native <dialog>: the browser traps focus, closes on Esc
  // and restores focus to where it was.
  // Sizes: "s" for a question with two buttons, "m" for a short form,
  // "l" for forms with lists or a folder tree. The title and the buttons stay
  // put; only the middle scrolls when the content is taller than the screen.
  let {
    title,
    onclose,
    children,
    actions,
    size = 'm',
  }: { title: string; onclose: () => void; children: Snippet; actions?: Snippet; size?: 's' | 'm' | 'l' } = $props();

  function open(node: HTMLDialogElement) {
    node.showModal();
  }

  function backdropClick(e: MouseEvent) {
    if (e.target === e.currentTarget) onclose();
  }
</script>

<dialog class={size} use:open {onclose} oncancel={onclose} onclick={backdropClick} aria-label={title}>
  <div class="frame">
    <h2>{title}</h2>
    <div class="body">{@render children()}</div>
    {#if actions}<div class="actions">{@render actions()}</div>{/if}
    <!-- Last in the document so that opening the dialog focuses its first field or button, not this. -->
    <button type="button" class="close" aria-label="Close" title="Close" onclick={onclose}><XIcon size={16} /></button>
  </div>
</dialog>

<style>
  dialog {
    --pad: var(--space-6);
    width: min(480px, calc(100vw - 2 * var(--space-4)));
    max-height: calc(100dvh - 2 * var(--space-6));
    padding: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-xl);
    background: var(--surface);
    color: var(--text);
    box-shadow: var(--shadow-float);
    overflow: hidden;
  }
  dialog.s {
    width: min(400px, calc(100vw - 2 * var(--space-4)));
  }
  dialog.l {
    width: min(600px, calc(100vw - 2 * var(--space-4)));
  }
  dialog::backdrop {
    background: rgb(8 10 24 / 0.45);
    backdrop-filter: blur(3px);
  }
  dialog[open] {
    display: flex;
    animation: pop 160ms ease-out;
  }
  @keyframes pop {
    from {
      opacity: 0;
      transform: translateY(6px) scale(0.985);
    }
  }
  .frame {
    position: relative;
    display: flex;
    flex: 1;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
  }
  h2 {
    flex: none;
    margin: 0;
    /* Room for the close button. */
    padding: var(--pad) calc(var(--pad) + 36px) var(--space-4) var(--pad);
    font-size: 17px;
    font-weight: 660;
    line-height: 1.3;
    letter-spacing: -0.015em;
  }
  .body {
    display: grid;
    /* minmax(0, …): wide content (a long name, a row of fields) shrinks instead of spilling out. */
    grid-template-columns: minmax(0, 1fr);
    align-content: start;
    gap: var(--space-4);
    min-height: 0;
    /* The few extra pixels keep focus rings from being cut by the scroll box. */
    padding: 2px var(--pad) var(--pad);
    overflow-y: auto;
    overscroll-behavior: contain;
  }
  .actions {
    display: flex;
    flex: none;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: var(--space-2);
    padding: var(--space-4) var(--pad);
    border-top: 1px solid var(--border);
    background: color-mix(in srgb, var(--surface-2) 55%, var(--surface));
  }
  .close {
    position: absolute;
    top: calc(var(--pad) - 5px);
    right: calc(var(--pad) - 6px);
    display: grid;
    place-items: center;
    width: 32px;
    height: 32px;
    padding: 0;
    border: 0;
    border-radius: var(--radius);
    background: none;
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  .close:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  @media (max-width: 767px) {
    /* A sheet from the bottom edge: full width, buttons within reach of the thumb. */
    dialog,
    dialog.s,
    dialog.l {
      --pad: var(--space-5);
      width: 100vw;
      max-width: none;
      max-height: calc(100dvh - var(--space-10));
      margin: auto 0 0;
      border-width: 1px 0 0;
      border-radius: var(--radius-xl) var(--radius-xl) 0 0;
    }
    dialog[open] {
      animation-name: rise;
    }
    .actions {
      padding-bottom: calc(var(--space-4) + env(safe-area-inset-bottom));
    }
    .actions :global(.btn) {
      flex: 1 1 auto;
      height: 42px;
    }
  }
  @keyframes rise {
    from {
      transform: translateY(24px);
      opacity: 0;
    }
  }
</style>
