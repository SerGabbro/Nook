<script lang="ts">
  import ChevronIcon from '@lucide/svelte/icons/chevron-right';
  import FolderIcon from '@lucide/svelte/icons/folder';
  import { untrack } from 'svelte';
  import { listFiles } from '../filesApi';
  import Self from './FolderPicker.svelte';

  // A lazily loaded folder tree. `blocked` are paths that cannot be chosen
  // (the items being moved: a folder cannot go inside itself).
  let {
    vol,
    path = '',
    label,
    selected = $bindable(),
    blocked = [],
    depth = 0,
    startOpen = false,
  }: {
    vol: string;
    path?: string;
    label: string;
    selected: string | null;
    blocked?: string[];
    depth?: number;
    startOpen?: boolean;
  } = $props();

  let open = $state(false);
  let children = $state<{ name: string; path: string }[] | null>(null);
  let failed = $state(false);

  const isBlocked = $derived(blocked.some((b) => path === b || path.startsWith(b + '/')));

  async function load() {
    if (children) return;
    try {
      children = (await listFiles(vol, path)).entries.filter((e) => e.isDir);
    } catch {
      failed = true;
      children = [];
    }
  }

  function toggle() {
    open = !open;
    if (open) load();
  }

  // Only the initial value matters: the root starts expanded.
  if (untrack(() => startOpen)) toggle();
</script>

<div class="node">
  <div class="row depth-{Math.min(depth, 8)}" class:selected={selected === path} class:blocked={isBlocked}>
    <button type="button" class="twist" class:open aria-label={open ? 'Collapse' : 'Expand'} aria-expanded={open} disabled={isBlocked} onclick={toggle}>
      <ChevronIcon size={14} />
    </button>
    <button type="button" class="pick" disabled={isBlocked} aria-pressed={selected === path} onclick={() => (selected = path)} ondblclick={toggle}>
      <FolderIcon size={15} />
      <span>{label}</span>
    </button>
  </div>
  {#if open && !isBlocked}
    {#if children === null}
      <p class="note depth-{Math.min(depth + 1, 8)}">Loading…</p>
    {:else if failed}
      <p class="note depth-{Math.min(depth + 1, 8)}">Could not load this folder.</p>
    {:else}
      {#each children as child (child.path)}
        <Self {vol} path={child.path} label={child.name} bind:selected {blocked} depth={depth + 1} />
      {/each}
    {/if}
  {/if}
</div>

<style>
  .row {
    display: flex;
    align-items: center;
    border-radius: var(--radius-s);
  }
  .row:hover:not(.blocked) {
    background: var(--surface-2);
  }
  .row.selected {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .row.blocked {
    opacity: 0.45;
  }
  /* Indentation by class: the CSP allows no inline styles. */
  .depth-1 {
    padding-left: 16px;
  }
  .depth-2 {
    padding-left: 32px;
  }
  .depth-3 {
    padding-left: 48px;
  }
  .depth-4 {
    padding-left: 64px;
  }
  .depth-5 {
    padding-left: 80px;
  }
  .depth-6 {
    padding-left: 96px;
  }
  .depth-7 {
    padding-left: 112px;
  }
  .depth-8 {
    padding-left: 128px;
  }
  button {
    border: 0;
    background: none;
    color: inherit;
    cursor: pointer;
  }
  button:disabled {
    cursor: default;
  }
  button:focus-visible {
    outline-offset: -2px;
    border-radius: var(--radius-s);
  }
  .twist {
    display: grid;
    place-items: center;
    flex: none;
    width: 24px;
    height: 30px;
    padding: 0;
    color: var(--muted);
    transition: transform var(--transition);
  }
  .twist.open {
    transform: rotate(90deg);
  }
  .pick {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    flex: 1;
    min-width: 0;
    height: 30px;
    padding: 0 var(--space-2) 0 0;
    text-align: left;
  }
  .pick span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .note {
    margin: 0;
    padding-top: var(--space-1);
    padding-bottom: var(--space-1);
    color: var(--muted);
    font-size: 12px;
  }
  .note.depth-1 {
    padding-left: 40px;
  }
</style>
