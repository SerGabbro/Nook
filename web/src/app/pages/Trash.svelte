<script lang="ts">
  import RotateIcon from '@lucide/svelte/icons/rotate-ccw';
  import TrashIcon from '@lucide/svelte/icons/trash-2';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import XIcon from '@lucide/svelte/icons/x';
  import { SvelteSet } from 'svelte/reactivity';
  import { errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import { deleteTrash, emptyTrash, listTrash, parentPath, restoreTrash, type TrashItem } from '../../lib/filesApi';
  import { formatBytes, formatDate, plural } from '../../lib/format';
  import { toast } from '../../lib/toast.svelte';
  import { findVolume, refreshVolumes, volumes } from '../../lib/volumes.svelte';

  // The trash of one volume: my own, or a shared space's (every member sees
  // it; members who can edit can restore from it).
  let { vol }: { vol: string } = $props();

  const spaces = $derived(volumes.list.filter((v) => v.kind === 'space'));
  const rootLabel = $derived(vol === 'me' ? 'Files' : (findVolume(vol)?.name ?? 'Shared space'));

  let items = $state<TrashItem[] | null>(null);
  let days = $state(30);
  let total = $state(0);
  let canWrite = $state(true);
  let loadError = $state('');
  const selected = new SvelteSet<string>();
  const selection = $derived((items ?? []).filter((i) => selected.has(i.id)));
  const allSelected = $derived(!!items && items.length > 0 && selection.length === items.length);

  async function load() {
    try {
      const res = await listTrash(vol);
      items = res.items;
      days = res.days;
      total = res.size;
      canWrite = res.canWrite;
      loadError = '';
      for (const id of selected) if (!res.items.some((i) => i.id === id)) selected.delete(id);
    } catch (e) {
      items = [];
      loadError = errorMessage(e);
    }
  }

  $effect(() => {
    void vol;
    items = null;
    selected.clear();
    load();
  });

  function toggle(id: string) {
    if (selected.has(id)) selected.delete(id);
    else selected.add(id);
  }
  function toggleAll() {
    if (allSelected) selected.clear();
    else for (const i of items ?? []) selected.add(i.id);
  }

  function daysLeft(i: TrashItem): string {
    const left = Math.max(0, Math.ceil((i.expiresAt * 1000 - Date.now()) / 86_400_000));
    return left <= 1 ? 'Removed within a day' : `${left} days left`;
  }

  async function restore(targets: TrashItem[]) {
    if (targets.length === 0) return;
    const ids = new Set(targets.map((i) => i.id));
    // Optimistic: take them out of the list now, reload if the server refuses.
    items = (items ?? []).filter((i) => !ids.has(i.id));
    selected.clear();
    try {
      const { restored } = await restoreTrash(vol, [...ids]);
      const renamed = restored.filter((p, n) => p !== targets[n]?.originalPath).length;
      toast(
        `Restored ${plural(restored.length, 'item')}.` +
          (renamed > 0 ? ` ${renamed === 1 ? 'One was' : `${renamed} were`} renamed because the original name was taken.` : ''),
      );
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    refreshVolumes();
    load();
  }

  // Erasing is the one irreversible action in the app: always confirmed.
  let confirming = $state<{ targets: TrashItem[] | 'all'; busy: boolean } | null>(null);

  async function erase() {
    if (!confirming || confirming.busy) return;
    const { targets } = confirming;
    confirming.busy = true;
    try {
      const { deleted } = targets === 'all' ? await emptyTrash(vol) : await deleteTrash(vol, targets.map((i) => i.id));
      toast(`Deleted ${plural(deleted, 'item')} for good.`);
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    confirming = null;
    selected.clear();
    refreshVolumes();
    load();
  }
</script>

<div class="head">
  {#if selection.length > 0}
    <div class="selection-bar" role="toolbar" aria-label="Selection">
      <button type="button" class="tool icon-only" aria-label="Clear selection" title="Clear selection" onclick={() => selected.clear()}>
        <XIcon size={16} />
      </button>
      <strong class="tabular">{selection.length} selected</strong>
      <span class="spacer"></span>
      {#if canWrite}
        <button type="button" class="tool" onclick={() => restore(selection)}><RotateIcon size={15} /><span>Restore</span></button>
        <button type="button" class="tool danger" onclick={() => (confirming = { targets: selection, busy: false })}>
          <TrashIcon size={15} /><span>Delete forever</span>
        </button>
      {/if}
    </div>
  {:else}
    <div>
      <h1>Trash</h1>
      <p class="sub">
        Items are deleted for good after {days} days.
        {#if total > 0}<span class="tabular">{formatBytes(total)} in the trash still count toward {vol === 'me' ? 'your' : 'this space’s'} storage.</span>{/if}
      </p>
    </div>
    {#if canWrite && items && items.length > 0}
      <Button onclick={() => (confirming = { targets: 'all', busy: false })}><TrashIcon size={15} />Empty trash</Button>
    {/if}
  {/if}
</div>

{#if spaces.length > 0}
  <nav class="vols" aria-label="Trash of">
    <a href="/trash" aria-current={vol === 'me' ? 'page' : undefined}>My files</a>
    {#each spaces as s (s.id)}
      <a href="/trash/{s.id}" aria-current={vol === s.id ? 'page' : undefined}>{s.name}</a>
    {/each}
  </nav>
{/if}

<section class="panel">
  {#if items === null}
    <div class="skeleton" aria-busy="true" aria-label="Loading">
      {#each [0, 1, 2] as i (i)}
        <div class="skeleton-row"><span class="bone tile"></span><span class="bone line"></span></div>
      {/each}
    </div>
  {:else if loadError}
    <EmptyState title="The trash could not be opened" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if items.length === 0}
    <EmptyState title="Trash is empty" text="Deleted files wait here for {days} days, so nothing is lost by accident.">
      {#snippet icon()}<TrashIcon size={22} />{/snippet}
    </EmptyState>
  {:else}
    <table>
      <thead>
        <tr>
          <th class="check"><input type="checkbox" checked={allSelected} aria-label="Select all" onchange={toggleAll} /></th>
          <th>Name</th>
          <th class="when">Deleted</th>
          <th class="size">Size</th>
          <th class="act"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each items as item (item.id)}
          <tr class:selected={selected.has(item.id)}>
            <td class="check">
              <input type="checkbox" checked={selected.has(item.id)} aria-label="Select {item.name}" onchange={() => toggle(item.id)} />
            </td>
            <td>
              <div class="name-cell">
                <FileIcon name={item.name} isDir={item.isDir} />
                <div class="name-text">
                  <span class="name">{item.name}</span>
                  <span class="from">from {parentPath(item.originalPath) || rootLabel}</span>
                </div>
              </div>
            </td>
            <td class="when">
              <span class="tabular">{formatDate(item.deletedAt * 1000)}</span>
              <span class="from">{item.deletedBy ? `${item.byDevice ? 'by device' : 'by'} ${item.deletedBy} · ` : ''}{daysLeft(item)}</span>
            </td>
            <td class="size tabular">{formatBytes(item.size)}</td>
            <td class="act">
              {#if canWrite}
                <button type="button" class="row-action" aria-label="Restore {item.name}" title="Restore" onclick={() => restore([item])}>
                  <RotateIcon size={15} />
                </button>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

{#if confirming}
  {@const n = confirming.targets === 'all' ? (items?.length ?? 0) : confirming.targets.length}
  <Dialog size="s" title={confirming.targets === 'all' ? 'Empty the trash?' : `Delete ${plural(n, 'item')} forever?`} onclose={() => (confirming = null)}>
    <p class="dialog-text">
      {n === 1 ? 'This item' : `These ${n} items`} will be erased from the server. This cannot be undone.
    </p>
    {#snippet actions()}
      <Button onclick={() => (confirming = null)}>Cancel</Button>
      <Button variant="danger" loading={confirming?.busy} onclick={erase}>Delete forever</Button>
    {/snippet}
  </Dialog>
{/if}

<style>
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    min-height: 44px;
  }
  h1 {
    margin: 0;
    font-size: var(--title-size);
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  .sub {
    margin: 2px 0 0;
    color: var(--muted);
  }
  .vols {
    display: flex;
    gap: var(--space-1);
    overflow-x: auto;
  }
  .vols a {
    flex: none;
    max-width: 220px;
    padding: 5px var(--space-3);
    overflow: hidden;
    border-radius: var(--radius-s);
    color: var(--muted);
    font-weight: 550;
    text-decoration: none;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .vols a:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .vols a[aria-current='page'] {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .selection-bar {
    display: flex;
    align-items: center;
    gap: var(--space-1);
    width: 100%;
    height: 36px;
    padding: 0 var(--space-1);
    border-radius: var(--radius);
    background: var(--accent-soft);
  }
  .selection-bar strong {
    margin-left: var(--space-1);
    font-weight: 600;
  }
  .spacer {
    flex: 1;
  }
  .tool {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    height: 28px;
    padding: 0 var(--space-2);
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--text);
    font-weight: 550;
    cursor: pointer;
  }
  .tool:hover {
    background: color-mix(in srgb, var(--accent) 14%, transparent);
  }
  .tool.icon-only {
    width: 28px;
    justify-content: center;
    padding: 0;
  }
  .tool.danger {
    color: var(--danger);
  }
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  table {
    width: 100%;
    border-collapse: collapse;
    table-layout: fixed;
  }
  th {
    height: 36px;
    padding: 0 var(--space-3);
    border-bottom: 1px solid var(--border);
    color: var(--muted);
    font-size: 12px;
    font-weight: 550;
    text-align: left;
  }
  td {
    height: 52px;
    padding: 0 var(--space-3);
    border-bottom: 1px solid var(--border);
  }
  tbody tr:last-child td {
    border-bottom: 0;
  }
  tbody tr:hover {
    background: var(--surface-2);
  }
  tbody tr.selected {
    background: var(--accent-soft);
  }
  .check {
    width: 40px;
    padding-right: 0;
  }
  .when {
    width: 230px;
  }
  .size {
    width: 96px;
    color: var(--muted);
    text-align: right;
    white-space: nowrap;
  }
  .act {
    width: 52px;
    text-align: right;
  }
  input[type='checkbox'] {
    width: 15px;
    height: 15px;
    margin: 0;
    accent-color: var(--accent);
    cursor: pointer;
    vertical-align: middle;
  }
  .name-cell {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }
  .name-text,
  td.when {
    min-width: 0;
    line-height: 1.35;
  }
  .name-text {
    display: grid;
  }
  .name,
  .from {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name {
    font-weight: 500;
  }
  .from {
    display: block;
    color: var(--muted);
    font-size: 12px;
  }
  .row-action {
    display: inline-grid;
    place-items: center;
    width: 30px;
    height: 30px;
    padding: 0;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    cursor: pointer;
  }
  .row-action:hover {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
  }
  .dialog-text {
    margin: 0;
    color: var(--muted);
  }
  .skeleton-row {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    height: 52px;
    padding: 0 var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  .skeleton-row:last-child {
    border-bottom: 0;
  }
  .bone {
    border-radius: var(--radius-s);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  .bone.tile {
    width: 30px;
    height: 30px;
  }
  .bone.line {
    width: 34%;
    height: 12px;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }
  @media (max-width: 767px) {
    /* Fingers, not pointers. */
    input[type='checkbox'] {
      width: 20px;
      height: 20px;
    }
    .when {
      display: none;
    }
    .size {
      width: 80px;
    }
    .tool span {
      display: none;
    }
    .head {
      align-items: flex-start;
    }
  }
</style>
