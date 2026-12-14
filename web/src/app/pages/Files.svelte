<script lang="ts">
  import ArrowDownIcon from '@lucide/svelte/icons/arrow-down';
  import ArrowUpIcon from '@lucide/svelte/icons/arrow-up';
  import CheckIcon from '@lucide/svelte/icons/check';
  import MinusIcon from '@lucide/svelte/icons/minus';
  import MoreIcon from '@lucide/svelte/icons/ellipsis';
  import DownloadIcon from '@lucide/svelte/icons/download';
  import EyeIcon from '@lucide/svelte/icons/eye';
  import ExternalIcon from '@lucide/svelte/icons/external-link';
  import FolderInputIcon from '@lucide/svelte/icons/folder-input';
  import FolderOpenIcon from '@lucide/svelte/icons/folder-open';
  import FolderPlusIcon from '@lucide/svelte/icons/folder-plus';
  import PencilIcon from '@lucide/svelte/icons/pencil';
  import RefreshIcon from '@lucide/svelte/icons/refresh-cw';
  import SettingsIcon from '@lucide/svelte/icons/settings-2';
  import UsersIcon from '@lucide/svelte/icons/users';
  import SendIcon from '@lucide/svelte/icons/send';
  import TrashIcon from '@lucide/svelte/icons/trash-2';
  import UploadIcon from '@lucide/svelte/icons/upload';
  import XIcon from '@lucide/svelte/icons/x';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { SvelteSet } from 'svelte/reactivity';
  import { errorMessage } from '../../lib/api';
  import Breadcrumbs from '../../lib/components/Breadcrumbs.svelte';
  import Button from '../../lib/components/Button.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import FolderPicker from '../../lib/components/FolderPicker.svelte';
  import Input from '../../lib/components/Input.svelte';
  import { fromDrop, hasFiles } from '../../lib/dropfiles';
  import {
    deleteEntries,
    downloadUrl,
    encodePath,
    joinPath,
    listFiles,
    makeFolder,
    moveEntry,
    parentPath,
    zipUrl,
    type Entry,
  } from '../../lib/filesApi';
  import { canOpenInline, formatBytes, formatDate, plural } from '../../lib/format';
  import { navigate } from '../../lib/router.svelte';
  import { toast } from '../../lib/toast.svelte';
  import { sendDraft } from '../../lib/transfersApi.svelte';
  import { uploads } from '../../lib/uploads.svelte';
  import { openPicker, uploadPicked, uploadTarget } from '../../lib/uploadTarget.svelte';
  import { refreshVolumes } from '../../lib/volumes.svelte';
  import { syncedAncestor, syncedWith } from '../../lib/synced.svelte';

  // The file browser for one volume. `base` is the app URL of the volume's
  // root ("/files"); `path` is the folder being shown.
  // In a shared space, onmanage opens its settings (members, rename, leave).
  let {
    vol,
    rootLabel,
    base,
    path,
    onmanage,
    canManage = false,
  }: { vol: string; rootLabel: string; base: string; path: string; onmanage?: () => void; canManage?: boolean } = $props();

  /** This folder, or one above it, is kept in sync with a computer. */
  const syncHere = $derived(syncedAncestor(vol, path));
  const devicesText = (names: string[]) => (names.length <= 2 ? names.join(' and ') : `${names.slice(0, 2).join(', ')} and ${names.length - 2} more`);

  // ── Listing ────────────────────────────────────────────────────────────
  let entries = $state<Entry[] | null>(null); // null while the first load is running
  let canWrite = $state(true);
  let loadError = $state('');
  let loadToken = 0;

  async function load(showSkeleton: boolean) {
    const token = ++loadToken;
    const [v, p] = [vol, path];
    if (showSkeleton) {
      entries = null;
      loadError = '';
    }
    try {
      const res = await listFiles(v, p);
      if (token !== loadToken) return; // the user has already moved on
      entries = res.entries;
      canWrite = res.canWrite;
      loadError = '';
      // Drop selections of things that are gone.
      for (const name of selected) if (!res.entries.some((e) => e.name === name)) selected.delete(name);
    } catch (e) {
      if (token !== loadToken) return;
      entries = [];
      loadError = errorMessage(e);
    }
  }

  // A new folder: start clean.
  $effect(() => {
    void vol;
    void path;
    selected.clear();
    renaming = null;
    menu = null;
    load(true);
  });
  // A finished upload: refresh quietly.
  let seenLanded = uploads.landed;
  $effect(() => {
    if (uploads.landed !== seenLanded) {
      seenLanded = uploads.landed;
      load(false);
    }
  });
  $effect(() => {
    uploadTarget.vol = vol;
    uploadTarget.dir = path;
    uploadTarget.canWrite = canWrite;
  });

  // ── Sorting ────────────────────────────────────────────────────────────
  type SortKey = 'name' | 'size' | 'mtime';
  let sortKey = $state<SortKey>('name');
  let sortDir = $state<1 | -1>(1);
  const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

  const sorted = $derived.by(() => {
    const list = [...(entries ?? [])];
    list.sort((a, b) => {
      if (a.isDir !== b.isDir) return a.isDir ? -1 : 1; // folders always first
      let d = 0;
      if (sortKey === 'size') d = a.size - b.size;
      else if (sortKey === 'mtime') d = a.mtime - b.mtime;
      return (d || collator.compare(a.name, b.name)) * sortDir;
    });
    return list;
  });

  function sortBy(key: SortKey) {
    if (sortKey === key) sortDir = sortDir === 1 ? -1 : 1;
    else {
      sortKey = key;
      sortDir = key === 'name' ? 1 : -1; // biggest / newest first
    }
  }

  // ── Selection ──────────────────────────────────────────────────────────
  const selected = new SvelteSet<string>();
  let anchor: string | null = null;
  const selection = $derived(sorted.filter((e) => selected.has(e.name)));
  const allSelected = $derived(sorted.length > 0 && selection.length === sorted.length);

  function selectRange(to: string) {
    const names = sorted.map((e) => e.name);
    const i = names.indexOf(anchor ?? to);
    const j = names.indexOf(to);
    if (i < 0 || j < 0) return;
    for (const n of names.slice(Math.min(i, j), Math.max(i, j) + 1)) selected.add(n);
  }

  // A click anywhere on a row adds it to the selection or takes it out, so
  // picking several things needs no modifier key (and works with a finger).
  // Shift extends from the last row touched; a double click opens.
  function toggle(name: string, e: MouseEvent) {
    if (e.shiftKey && anchor !== null) selectRange(name);
    else if (selected.has(name)) selected.delete(name);
    else selected.add(name);
    anchor = name;
  }

  const onControl = (e: MouseEvent) => !!(e.target as Element).closest('a, input, button');

  function rowClick(e: MouseEvent, entry: Entry) {
    if (onControl(e)) return;
    toggle(entry.name, e);
  }

  function rowDblClick(e: MouseEvent, entry: Entry) {
    if (onControl(e)) return;
    // The two clicks already toggled it twice: the selection is as it was.
    open(entry);
  }

  function toggleAll() {
    if (allSelected) selected.clear();
    else for (const e of sorted) selected.add(e.name);
  }

  /** Total size of the selection, when it is only files (a folder's size is not known here). */
  const selectionBytes = $derived(selection.some((e) => e.isDir) ? null : selection.reduce((n, e) => n + e.size, 0));

  // Phones: the selection bar takes the place of the floating Upload button.
  $effect(() => {
    document.documentElement.classList.toggle('selecting', selection.length > 0);
    return () => document.documentElement.classList.remove('selecting');
  });

  // ── Opening and downloading ────────────────────────────────────────────
  const folderHref = (e: Entry) => `${base}/${encodePath(e.path)}`;

  function triggerDownload(url: string) {
    const a = document.createElement('a');
    a.href = url;
    a.download = '';
    document.body.append(a);
    a.click();
    a.remove();
  }

  function open(entry: Entry) {
    if (entry.isDir) navigate(folderHref(entry));
    else if (canOpenInline(entry.name)) window.open(downloadUrl(vol, entry.path, true), '_blank', 'noopener');
    else triggerDownload(downloadUrl(vol, entry.path));
  }

  function downloadSelection() {
    const items = selection;
    if (items.length === 0) return;
    const [first] = items;
    if (items.length === 1 && first && !first.isDir) triggerDownload(downloadUrl(vol, first.path));
    else triggerDownload(zipUrl(vol, items.map((e) => e.path)));
  }

  /** Where the download button of a row points: the file, or the folder as a zip. */
  const rowDownload = (e: Entry) => (e.isDir ? zipUrl(vol, [e.path]) : downloadUrl(vol, e.path));

  // Hands the selection to the Transfers page, which opens "New transfer" with it.
  function sendSelection() {
    if (selection.length === 0) return;
    sendDraft.cloud = selection.map((e) => ({ vol, path: e.path, name: e.name, isDir: e.isDir }));
    navigate('/transfers');
  }

  // ── New folder ─────────────────────────────────────────────────────────
  let newFolder = $state<{ name: string; error: string; busy: boolean } | null>(null);

  async function createFolder(e: SubmitEvent) {
    e.preventDefault();
    const form = newFolder;
    if (!form || form.busy) return;
    const name = form.name.trim();
    if (!name) return;
    form.busy = true;
    try {
      await makeFolder(vol, joinPath(path, name));
      newFolder = null;
      await load(false);
    } catch (err) {
      form.error = errorMessage(err);
      form.busy = false;
    }
  }

  // ── Rename (inline, optimistic) ────────────────────────────────────────
  let renaming = $state<string | null>(null);
  let renameValue = $state('');

  function startRename(entry: Entry) {
    renaming = entry.name;
    renameValue = entry.name;
    menu = null;
  }

  function focusName(node: HTMLInputElement) {
    node.focus();
    // Select the name without its extension, as file managers do.
    const dot = node.value.lastIndexOf('.');
    node.setSelectionRange(0, dot > 0 ? dot : node.value.length);
  }

  async function commitRename() {
    const from = renaming;
    const to = renameValue.trim();
    renaming = null;
    const entry = entries?.find((e) => e.name === from);
    if (!entry || !from || !to || to === from) return;
    const before = { ...entry };
    // Show the new name at once; put the old one back if the server refuses.
    entry.name = to;
    entry.path = joinPath(path, to);
    selected.delete(from);
    try {
      await moveEntry(vol, before.path, entry.path);
    } catch (err) {
      entry.name = before.name;
      entry.path = before.path;
      toast(errorMessage(err), 'error');
    }
  }

  function renameKey(e: KeyboardEvent) {
    e.stopPropagation();
    if (e.key === 'Enter') commitRename();
    else if (e.key === 'Escape') renaming = null;
  }

  // ── Delete (to trash, optimistic) ──────────────────────────────────────
  let deleting = $state<Entry[] | null>(null);

  async function confirmDelete() {
    const items = deleting ?? [];
    deleting = null;
    if (items.length === 0 || !entries) return;
    const paths = new Set(items.map((e) => e.path));
    entries = entries.filter((e) => !paths.has(e.path));
    selected.clear();
    try {
      await deleteEntries(vol, [...paths]);
      toast(`Moved ${plural(items.length, 'item')} to the trash.`);
      refreshVolumes();
    } catch (err) {
      toast(errorMessage(err), 'error');
      load(false);
    }
  }

  // ── Move ───────────────────────────────────────────────────────────────
  let moving = $state<{ items: Entry[]; dest: string | null; busy: boolean } | null>(null);

  async function confirmMove() {
    if (!moving || moving.dest === null || moving.busy) return;
    const { items, dest } = moving;
    moving.busy = true;
    let moved = 0;
    try {
      for (const item of items) {
        await moveEntry(vol, item.path, joinPath(dest, item.name));
        moved++;
      }
      toast(`Moved ${plural(moved, 'item')} to ${dest ? dest.slice(dest.lastIndexOf('/') + 1) : rootLabel}.`);
    } catch (err) {
      toast(errorMessage(err), 'error');
    }
    moving = null;
    selected.clear();
    load(false);
  }

  // ── Context menu ───────────────────────────────────────────────────────
  let menu = $state<{ x: number; y: number } | null>(null);

  // The menu acts on the selection. Asked for on a row outside it, that row
  // becomes the selection first.
  function menuFor(entry: Entry, x: number, y: number) {
    if (!selected.has(entry.name)) {
      selected.clear();
      selected.add(entry.name);
      anchor = entry.name;
    }
    // Keep the menu on screen.
    menu = { x: Math.max(8, Math.min(x, window.innerWidth - 200)), y: Math.max(8, Math.min(y, window.innerHeight - 256)) };
  }

  function openMenu(e: MouseEvent, entry: Entry) {
    e.preventDefault();
    menuFor(entry, e.clientX, e.clientY);
  }

  /** The "more" button of a row: the same menu, hung under the button. */
  function moreMenu(e: MouseEvent, entry: Entry) {
    const r = (e.currentTarget as Element).getBoundingClientRect();
    menuFor(entry, r.right - 180, r.bottom + 4);
  }

  function menuAction(fn: () => void) {
    menu = null;
    fn();
  }

  // ── Keyboard ───────────────────────────────────────────────────────────
  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && menu) {
      menu = null;
      return;
    }
    const t = e.target as Element;
    if (t.closest('input, textarea, select, dialog') || document.querySelector('dialog[open]')) return;
    const one = selection.length === 1 ? selection[0] : undefined;
    if (e.key === 'Delete' && selection.length > 0 && canWrite) deleting = selection;
    else if (e.key === 'F2' && one && canWrite) {
      e.preventDefault();
      startRename(one);
    } else if (e.key === 'a' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      for (const entry of sorted) selected.add(entry.name);
    } else if (e.key === 'Enter' && one && !t.closest('a, button')) open(one);
    else if (e.key === 'Backspace' && path) navigate(path.includes('/') ? `${base}/${encodePath(parentPath(path))}` : base);
    else if (e.key === 'Escape') selected.clear();
  }

  // ── Drag & drop ────────────────────────────────────────────────────────
  let dragDepth = $state(0);

  function onDragEnter(e: DragEvent) {
    if (hasFiles(e)) dragDepth++;
  }
  function onDragLeave(e: DragEvent) {
    if (hasFiles(e)) dragDepth = Math.max(0, dragDepth - 1);
  }
  function onDragOver(e: DragEvent) {
    if (hasFiles(e)) e.preventDefault(); // required for drop to fire
  }
  async function onDrop(e: DragEvent) {
    if (!hasFiles(e) || !e.dataTransfer) return;
    e.preventDefault();
    dragDepth = 0;
    if (!canWrite) {
      toast('You can view this space but not add files to it.', 'error');
      return;
    }
    try {
      const dropped = await fromDrop(e.dataTransfer);
      uploadPicked(dropped.files, dropped.emptyDirs);
    } catch {
      toast('Those files could not be read.', 'error');
    }
  }
</script>

<svelte:window
  onkeydown={onKeydown}
  ondragenter={onDragEnter}
  ondragleave={onDragLeave}
  ondragover={onDragOver}
  ondrop={onDrop}
  onclick={(e) => {
    if (!(e.target as Element).closest('.more')) menu = null;
  }}
  onscroll={() => (menu = null)}
/>

<div class="head">
  <div class="where">
    <Breadcrumbs root={rootLabel} {base} {path} />
    {#if syncHere}
      <a class="chip synced" href="/sync" title="Kept in sync with {syncHere.devices.join(', ')}">
        <RefreshIcon size={12} />Synced with {devicesText(syncHere.devices)}
      </a>
    {/if}
  </div>
  <div class="head-actions">
    {#if !canWrite && entries !== null && !loadError}
      <span class="chip" title="You can open and download files here, but not change them."><EyeIcon size={13} />View only</span>
    {/if}
    {#if onmanage}
      <Button onclick={onmanage}>
        {#if canManage}<SettingsIcon size={15} />Space settings{:else}<UsersIcon size={15} />Members{/if}
      </Button>
    {/if}
    {#if canWrite}
      <Button onclick={() => (newFolder = { name: '', error: '', busy: false })}><FolderPlusIcon size={15} />New folder</Button>
    {/if}
  </div>
</div>

<section class="panel">
  {#if entries === null}
    <div class="skeleton" aria-busy="true" aria-label="Loading">
      {#each [0, 1, 2, 3, 4, 5] as i (i)}
        <div class="skeleton-row"><span class="bone tile"></span><span class="bone line w{i % 3}"></span></div>
      {/each}
    </div>
  {:else if loadError}
    <EmptyState title="This folder could not be opened" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if sorted.length === 0}
    <EmptyState title="This folder is empty" text={canWrite ? 'Drop files or folders anywhere on this page, or use the Upload button.' : ''}>
      {#snippet icon()}<FolderOpenIcon size={22} />{/snippet}
    </EmptyState>
    {#if canWrite}
      <div class="empty-action"><Button variant="primary" onclick={openPicker}><UploadIcon size={15} />Upload files</Button></div>
    {/if}
  {:else}
    <table>
      <thead>
        <tr>
          <th class="check">
            <button
              type="button"
              class="box"
              class:on={selection.length > 0}
              role="checkbox"
              aria-checked={allSelected ? 'true' : selection.length > 0 ? 'mixed' : 'false'}
              aria-label="Select all"
              title={allSelected ? 'Clear selection' : 'Select all'}
              onclick={toggleAll}
            >
              {#if allSelected}<CheckIcon size={12} strokeWidth={3.2} />{:else if selection.length > 0}<MinusIcon size={12} strokeWidth={3.2} />{/if}
            </button>
          </th>
          {#each [['name', 'Name'], ['size', 'Size'], ['mtime', 'Modified']] as const as [key, label] (key)}
            <th class={key} aria-sort={sortKey === key ? (sortDir === 1 ? 'ascending' : 'descending') : undefined}>
              <button type="button" class="sort" onclick={() => sortBy(key)}>
                {label}
                {#if sortKey === key}
                  {#if sortDir === 1}<ArrowUpIcon size={12} />{:else}<ArrowDownIcon size={12} />{/if}
                {/if}
              </button>
            </th>
          {/each}
          <th class="row-actions"><span class="offscreen">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each sorted as entry (entry.name)}
          <!-- Rows are a mouse convenience; the checkbox and the name link are the keyboard path. -->
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
          <tr
            class:selected={selected.has(entry.name)}
            onclick={(e) => rowClick(e, entry)}
            ondblclick={(e) => rowDblClick(e, entry)}
            oncontextmenu={(e) => openMenu(e, entry)}
          >
            <td class="check">
              <button
                type="button"
                class="box"
                class:on={selected.has(entry.name)}
                role="checkbox"
                aria-checked={selected.has(entry.name)}
                aria-label="Select {entry.name}"
                onclick={(e) => toggle(entry.name, e)}
              >
                {#if selected.has(entry.name)}<CheckIcon size={12} strokeWidth={3.2} />{/if}
              </button>
            </td>
            <td class="name">
              <div class="name-cell">
                <FileIcon name={entry.name} isDir={entry.isDir} synced={entry.isDir && !!syncedWith(vol, entry.path)} />
                {#if renaming === entry.name}
                  <input
                    class="rename"
                    type="text"
                    aria-label="New name for {entry.name}"
                    bind:value={renameValue}
                    use:focusName
                    onkeydown={renameKey}
                    onblur={commitRename}
                    spellcheck="false"
                  />
                {:else}
                  <div class="label">
                    {#if entry.isDir}
                      <a href={folderHref(entry)}>{entry.name}</a>
                    {:else if canOpenInline(entry.name)}
                      <a href={downloadUrl(vol, entry.path, true)} target="_blank" rel="noopener">{entry.name}</a>
                    {:else}
                      <a href={downloadUrl(vol, entry.path)} download>{entry.name}</a>
                    {/if}
                    <!-- Phones have no Size and Modified columns. -->
                    <span class="sub tabular">{entry.isDir ? 'Folder' : formatBytes(entry.size)} · {formatDate(entry.mtime)}</span>
                  </div>
                  {#if entry.isDir && syncedWith(vol, entry.path)}
                    <span class="sync-note" title="Synced with {syncedWith(vol, entry.path)?.join(', ')}">Synced</span>
                  {/if}
                {/if}
              </div>
            </td>
            <td class="size tabular">{entry.isDir ? '—' : formatBytes(entry.size)}</td>
            <td class="mtime tabular">{formatDate(entry.mtime)}</td>
            <td class="row-actions">
              <div class="row-tools">
                <a class="row-btn" href={rowDownload(entry)} download aria-label="Download {entry.name}" title={entry.isDir ? 'Download as zip' : 'Download'}>
                  <DownloadIcon size={16} />
                </a>
                <button type="button" class="row-btn more" aria-label="More actions for {entry.name}" title="More" aria-haspopup="menu" onclick={(e) => moreMenu(e, entry)}>
                  <MoreIcon size={16} />
                </button>
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

{#if selection.length > 0}
  <!-- Keeps the last rows clear of the bar. -->
  <div class="bar-room" aria-hidden="true"></div>
  <div class="selection-dock">
    <div class="selection-bar" role="toolbar" aria-label="Selection">
      <button type="button" class="tool icon-only" aria-label="Clear selection" title="Clear selection (Esc)" onclick={() => selected.clear()}>
        <XIcon size={16} />
      </button>
      <span class="count tabular">
        <strong>{selection.length} selected</strong>
        {#if selectionBytes !== null}<span class="bytes">{formatBytes(selectionBytes)}</span>{/if}
      </span>
      <span class="sep" aria-hidden="true"></span>
      <button type="button" class="tool primary" title={selection.length > 1 || selection[0]?.isDir ? 'Download as zip' : 'Download'} onclick={downloadSelection}>
        <DownloadIcon size={15} /><span>Download</span>
      </button>
      <button type="button" class="tool" title="Send as link" onclick={sendSelection}><SendIcon size={15} /><span>Send as link</span></button>
      {#if canWrite}
        <button type="button" class="tool" title="Move" onclick={() => (moving = { items: selection, dest: null, busy: false })}>
          <FolderInputIcon size={15} /><span>Move</span>
        </button>
        {#if selection.length === 1 && selection[0]}
          {@const only = selection[0]}
          <button type="button" class="tool" title="Rename (F2)" onclick={() => startRename(only)}><PencilIcon size={15} /><span>Rename</span></button>
        {/if}
        <button type="button" class="tool danger" title="Delete (Del)" onclick={() => (deleting = selection)}><TrashIcon size={15} /><span>Delete</span></button>
      {/if}
    </div>
  </div>
{/if}

{#if menu && selection.length > 0}
  {@const one = selection.length === 1 ? selection[0] : undefined}
  <div class="menu" role="menu" style:left="{menu.x}px" style:top="{menu.y}px">
    {#if one}
      <button type="button" role="menuitem" onclick={() => menuAction(() => open(one))}>
        <ExternalIcon size={15} />{one.isDir || canOpenInline(one.name) ? 'Open' : 'Download'}
      </button>
    {/if}
    {#if !one || one.isDir || canOpenInline(one.name)}
      <button type="button" role="menuitem" onclick={() => menuAction(downloadSelection)}><DownloadIcon size={15} />Download</button>
    {/if}
    <button type="button" role="menuitem" onclick={() => menuAction(sendSelection)}><SendIcon size={15} />Send as link</button>
    {#if canWrite}
      {#if one}
        <button type="button" role="menuitem" onclick={() => menuAction(() => startRename(one))}><PencilIcon size={15} />Rename</button>
      {/if}
      <button type="button" role="menuitem" onclick={() => menuAction(() => (moving = { items: selection, dest: null, busy: false }))}>
        <FolderInputIcon size={15} />Move
      </button>
      <button type="button" role="menuitem" class="danger" onclick={() => menuAction(() => (deleting = selection))}>
        <TrashIcon size={15} />Delete
      </button>
    {/if}
  </div>
{/if}

{#if newFolder}
  <Dialog size="s" title="New folder" onclose={() => (newFolder = null)}>
    <form id="new-folder" onsubmit={createFolder}>
      <Input label="Name" name="folder" bind:value={newFolder.name} error={newFolder.error} required autofocus />
    </form>
    {#snippet actions()}
      <Button onclick={() => (newFolder = null)}>Cancel</Button>
      <Button variant="primary" loading={newFolder?.busy} onclick={() => (document.getElementById('new-folder') as HTMLFormElement).requestSubmit()}>
        Create
      </Button>
    {/snippet}
  </Dialog>
{/if}

{#if deleting}
  {@const first = deleting[0]}
  <Dialog size="s" title={deleting.length === 1 && first ? `Delete “${first.name}”?` : `Delete ${deleting.length} items?`} onclose={() => (deleting = null)}>
    <p class="dialog-text">
      {deleting.length === 1 ? 'It' : 'They'} will be moved to the trash, where {deleting.length === 1 ? 'it stays' : 'they stay'} for 30 days.
    </p>
    {#snippet actions()}
      <Button onclick={() => (deleting = null)}>Cancel</Button>
      <Button variant="danger" onclick={confirmDelete}>Move to trash</Button>
    {/snippet}
  </Dialog>
{/if}

{#if moving}
  <Dialog title="Move {plural(moving.items.length, 'item')} to…" onclose={() => (moving = null)}>
    <div class="tree">
      <FolderPicker {vol} label={rootLabel} bind:selected={moving.dest} blocked={moving.items.filter((e) => e.isDir).map((e) => e.path)} startOpen />
    </div>
    {#snippet actions()}
      <Button onclick={() => (moving = null)}>Cancel</Button>
      <Button variant="primary" disabled={!moving || moving.dest === null || moving.dest === path} loading={moving?.busy} onclick={confirmMove}>
        Move here
      </Button>
    {/snippet}
  </Dialog>
{/if}

{#if dragDepth > 0}
  <div class="drop-overlay" aria-hidden="true">
    <div class="drop-card">
      <UploadIcon size={28} />
      <strong>Drop to upload</strong>
      <span>into {path ? path.slice(path.lastIndexOf('/') + 1) : rootLabel}</span>
    </div>
  </div>
{/if}

<style>
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    min-height: 36px;
  }
  .head-actions {
    display: flex;
    flex: none;
    align-items: center;
    gap: var(--space-2);
  }
  .where {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2) var(--space-3);
    min-width: 0;
  }
  .chip {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 var(--space-3);
    border: 1px solid var(--border);
    border-radius: 999px;
    background: var(--surface);
    color: var(--muted);
    font-size: 12px;
    font-weight: 550;
    text-decoration: none;
  }
  .chip.synced {
    border-color: color-mix(in srgb, var(--success) 30%, transparent);
    background: color-mix(in srgb, var(--success) 9%, transparent);
    color: color-mix(in srgb, var(--success) 85%, var(--text));
  }
  .chip.synced:hover {
    background: color-mix(in srgb, var(--success) 15%, transparent);
  }
  .sync-note {
    flex: none;
    padding: 0 6px;
    border-radius: 999px;
    background: color-mix(in srgb, var(--success) 11%, transparent);
    color: color-mix(in srgb, var(--success) 85%, var(--text));
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
  }
  /* The selection bar floats over the bottom of the page, in the middle of
     the content column (the sidebar is 248px wide). */
  .bar-room {
    height: 56px;
  }
  .selection-dock {
    position: fixed;
    right: 0;
    bottom: var(--space-6);
    left: 248px;
    z-index: 25;
    display: flex;
    justify-content: center;
    padding: 0 var(--space-4);
    pointer-events: none;
  }
  .selection-bar {
    display: flex;
    align-items: center;
    gap: var(--space-1);
    max-width: 100%;
    padding: 6px;
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-float);
    pointer-events: auto;
    animation: dock 180ms cubic-bezier(0.2, 0.9, 0.3, 1.2);
  }
  @keyframes dock {
    from {
      opacity: 0;
      transform: translateY(14px);
    }
  }
  .count {
    display: grid;
    padding: 0 var(--space-2) 0 var(--space-1);
    line-height: 1.25;
    white-space: nowrap;
  }
  .count strong {
    font-weight: 620;
  }
  .bytes {
    color: var(--muted);
    font-size: 12px;
  }
  .sep {
    align-self: stretch;
    width: 1px;
    margin: 4px var(--space-1);
    background: var(--border);
  }
  .tool {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: var(--space-2);
    height: 36px;
    padding: 0 var(--space-3);
    border: 0;
    border-radius: var(--radius);
    background: none;
    color: var(--text);
    font-weight: 550;
    white-space: nowrap;
    cursor: pointer;
    transition: background var(--transition);
  }
  .tool:hover {
    background: var(--surface-2);
  }
  .tool.icon-only {
    width: 36px;
    justify-content: center;
    padding: 0;
    color: var(--muted);
  }
  .tool.primary {
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 600;
  }
  .tool.primary:hover {
    background: color-mix(in srgb, var(--accent) 88%, var(--text));
  }
  .tool.danger {
    color: var(--danger);
  }
  .tool.danger:hover {
    background: color-mix(in srgb, var(--danger) 10%, transparent);
  }

  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  .empty-action {
    display: flex;
    justify-content: center;
    margin-top: calc(-1 * var(--space-8));
    padding-bottom: var(--space-12);
  }

  table {
    width: 100%;
    border-collapse: collapse;
    table-layout: fixed;
  }
  th {
    height: 38px;
    padding: 0 var(--space-3);
    border-bottom: 1px solid var(--border);
    color: var(--muted);
    font-size: 12px;
    font-weight: 550;
    text-align: left;
  }
  td {
    height: 48px;
    padding: 0 var(--space-3);
    border-bottom: 1px solid var(--border);
  }
  tbody tr:last-child td {
    border-bottom: 0;
  }
  tbody tr {
    transition: background var(--transition);
    cursor: default;
    /* Shift-click picks a range of rows, not a range of text. */
    user-select: none;
    -webkit-user-select: none;
  }
  tbody tr:hover {
    background: var(--surface-2);
  }
  tbody tr.selected {
    background: var(--accent-soft);
  }
  tbody tr.selected:hover {
    background: color-mix(in srgb, var(--accent) 14%, transparent);
  }
  .check {
    width: 44px;
    padding: 0;
  }
  /* The button fills its cell: a generous target around a small box. */
  .box {
    position: relative;
    display: grid;
    place-items: center;
    width: 44px;
    height: 44px;
    padding: 0;
    border: 0;
    background: none;
    color: var(--on-accent);
    cursor: pointer;
  }
  .box::before {
    content: '';
    position: absolute;
    inset: 13px;
    border: 1.5px solid var(--border-strong);
    border-radius: 5px;
    background: var(--surface);
    transition:
      background var(--transition),
      border-color var(--transition);
  }
  .box:hover::before {
    border-color: var(--accent);
  }
  .box.on::before {
    border-color: var(--accent);
    background: var(--accent);
  }
  .box :global(svg) {
    position: relative;
  }
  th .box {
    height: 37px;
  }
  th .box::before {
    inset: 9.5px 13px;
  }
  .row-actions {
    width: 88px;
    padding: 0 var(--space-2) 0 0;
  }
  .row-tools {
    display: flex;
    justify-content: flex-end;
    gap: 2px;
    opacity: 0;
    transition: opacity var(--transition);
  }
  tr:hover .row-tools,
  tr.selected .row-tools,
  .row-tools:focus-within {
    opacity: 1;
  }
  .row-btn {
    display: grid;
    place-items: center;
    width: 34px;
    height: 34px;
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
  .row-btn:hover {
    background: color-mix(in srgb, var(--text) 8%, transparent);
    color: var(--text);
  }
  /* No hover on a touch screen: the buttons are always there. */
  @media (hover: none) {
    .row-tools {
      opacity: 1;
    }
  }
  .size {
    width: 110px;
    color: var(--muted);
    text-align: right;
    white-space: nowrap;
  }
  .mtime {
    width: 160px;
    color: var(--muted);
  }
  th.size {
    text-align: right;
  }
  .sort {
    display: inline-flex;
    align-items: center;
    gap: var(--space-1);
    padding: 0;
    border: 0;
    background: none;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  .sort:hover {
    color: var(--text);
  }
  .name-cell {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }
  .label {
    display: grid;
    min-width: 0;
  }
  .sub {
    display: none;
    overflow: hidden;
    color: var(--muted);
    font-size: 12px;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name-cell a {
    overflow: hidden;
    color: var(--text);
    font-weight: 500;
    text-decoration: none;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name-cell a:hover {
    color: var(--accent);
    text-decoration: underline;
  }
  .rename {
    flex: 1;
    min-width: 0;
    height: 30px;
    padding: 0 var(--space-2);
    border: 1px solid var(--accent);
    border-radius: var(--radius-s);
    background: var(--surface);
  }

  /* Skeleton rows instead of a spinner. */
  .skeleton-row {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    height: 44px;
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
    height: 12px;
  }
  .w0 {
    width: 38%;
  }
  .w1 {
    width: 24%;
  }
  .w2 {
    width: 31%;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }

  .menu {
    position: fixed;
    z-index: 35;
    display: grid;
    min-width: 180px;
    padding: var(--space-1);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    box-shadow: var(--shadow-float);
  }
  .menu button {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    height: 32px;
    padding: 0 var(--space-3);
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--text);
    text-align: left;
    cursor: pointer;
  }
  .menu button:hover {
    background: var(--surface-2);
  }
  .menu .danger {
    color: var(--danger);
  }

  .dialog-text {
    margin: 0;
    color: var(--muted);
  }
  .tree {
    /* A fixed height: the dialog does not jump as folders open. */
    height: min(340px, 46dvh);
    padding: var(--space-1);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow-y: auto;
  }

  .drop-overlay {
    position: fixed;
    inset: 0;
    z-index: 50;
    display: grid;
    place-items: center;
    background: color-mix(in srgb, var(--accent) 14%, color-mix(in srgb, var(--bg) 80%, transparent));
    pointer-events: none;
  }
  .drop-card {
    display: grid;
    justify-items: center;
    gap: var(--space-1);
    padding: var(--space-8) var(--space-12);
    border: 2px dashed var(--accent);
    border-radius: var(--radius-l);
    background: var(--surface);
    color: var(--accent);
    box-shadow: var(--shadow-float);
  }
  .drop-card strong {
    margin-top: var(--space-2);
    color: var(--text);
    font-size: 15px;
  }
  .drop-card span {
    color: var(--muted);
  }

  @media (max-width: 767px) {
    .sort {
      min-height: 32px;
    }
    /* Size and date move under the name. */
    .mtime,
    .size {
      display: none;
    }
    .sub {
      display: block;
    }
    td {
      height: 56px;
    }
    .box {
      height: 56px;
    }
    .box::before {
      inset: 18px 12px;
    }
    .row-btn {
      width: 38px;
      height: 40px;
    }
    .head {
      flex-wrap: wrap;
    }
    .head-actions :global(.btn) {
      padding: 0 var(--space-3);
    }
    /* Above the tab bar, edge to edge, icons only: Download keeps its colour. */
    .selection-dock {
      bottom: calc(68px + env(safe-area-inset-bottom));
      left: 0;
      padding: 0 var(--space-3);
    }
    .selection-bar {
      width: 100%;
    }
    .count {
      flex: 1;
      min-width: 0;
    }
    .sep {
      display: none;
    }
    .tool span {
      display: none;
    }
    .tool {
      width: 40px;
      height: 40px;
      justify-content: center;
      padding: 0;
    }
    .tool.primary {
      width: 48px;
    }
  }
</style>
