<script lang="ts">
  import CopyIcon from '@lucide/svelte/icons/copy';
  import DownloadIcon from '@lucide/svelte/icons/download';
  import FolderInputIcon from '@lucide/svelte/icons/folder-input';
  import InboxIcon from '@lucide/svelte/icons/inbox';
  import LockIcon from '@lucide/svelte/icons/lock';
  import MoreIcon from '@lucide/svelte/icons/ellipsis';
  import SendIcon from '@lucide/svelte/icons/send';
  import TrashIcon from '@lucide/svelte/icons/trash-2';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { errorMessage } from '../../lib/api';
  import { copyText } from '../../lib/clipboard';
  import Button from '../../lib/components/Button.svelte';
  import CopyField from '../../lib/components/CopyField.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import FolderPicker from '../../lib/components/FolderPicker.svelte';
  import SegmentedControl from '../../lib/components/SegmentedControl.svelte';
  import Select from '../../lib/components/Select.svelte';
  import { folderUrl } from '../../lib/filesApi';
  import { formatBytes, formatDate, plural } from '../../lib/format';
  import { toast } from '../../lib/toast.svelte';
  import {
    deleteTransfer,
    deleteTransferFile,
    extendTransfer,
    folderName,
    getTransfer,
    lifetimes,
    listTransfers,
    revokeTransfer,
    saveToCloud,
    sendDraft,
    timeLeft,
    transferFileUrl,
    transferZipUrl,
    type CloudPick,
    type Transfer,
    type TransferDetail,
    type TransferFile,
  } from '../../lib/transfersApi.svelte';
  import { findVolume, refreshVolumes, volumes } from '../../lib/volumes.svelte';
  import ReceiveDialog from './ReceiveDialog.svelte';
  import SendDialog from './SendDialog.svelte';

  // Transfers live apart from the cloud: what you send is a copy held for
  // the link, and what people send you waits here, in the inbox, until you
  // save it into a folder or delete it.

  let transfers = $state<Transfer[] | null>(null); // null while the first load is running
  /** Received files and notes of each inbox, by transfer ID. */
  let inboxes = $state<Record<string, TransferDetail>>({});
  let maxDays = $state(30);
  let loadError = $state('');
  let view = $state<'inbox' | 'sent'>('inbox');
  let chosen = false; // the user picked a view: stop choosing for them

  async function load() {
    try {
      const res = await listTransfers();
      transfers = res.transfers;
      maxDays = res.maxDays;
      loadError = '';
      if (!chosen && !res.transfers.some((t) => t.kind === 'receive') && res.transfers.length > 0) view = 'sent';
      const withFiles = res.transfers.filter((t) => t.kind === 'receive' && t.inbox && t.files > 0);
      const details = await Promise.all(withFiles.map((t) => getTransfer(t.id).catch(() => null)));
      const next: Record<string, TransferDetail> = {};
      for (const d of details) if (d) next[d.transfer.id] = d;
      inboxes = next;
    } catch (e) {
      transfers = transfers ?? [];
      loadError = errorMessage(e);
    }
  }
  load();

  const received = $derived((transfers ?? []).filter((t) => t.kind === 'receive'));
  const sent = $derived((transfers ?? []).filter((t) => t.kind === 'send'));
  const waiting = $derived(received.reduce((n, t) => n + (t.inbox ? t.files : 0), 0));

  // ── Creating ───────────────────────────────────────────────────────────
  let sending = $state<{ cloud: CloudPick[] } | null>(null);
  let requesting = $state(false);

  // Arriving from "Send as link" in the file browser.
  $effect(() => {
    if (sendDraft.cloud) {
      sending = { cloud: sendDraft.cloud };
      sendDraft.cloud = null;
    }
  });

  function created(t: Transfer) {
    sending = null;
    requesting = false;
    view = t.kind === 'send' ? 'sent' : 'inbox';
    chosen = true;
    load();
    refreshVolumes(); // a send link's copies count toward my storage
    show(t, true);
  }

  // ── One transfer ───────────────────────────────────────────────────────
  let open = $state<{
    detail: TransferDetail | null;
    transfer: Transfer;
    fresh: boolean;
    extendBy: string;
    confirm: '' | 'revoke' | 'delete';
    busy: boolean;
  } | null>(null);
  const options = $derived(lifetimes(maxDays));

  async function show(t: Transfer, fresh = false) {
    open = { detail: null, transfer: t, fresh, extendBy: options.at(-2)?.value ?? options.at(-1)?.value ?? '3600', confirm: '', busy: false };
    try {
      const detail = await getTransfer(t.id);
      if (open?.transfer.id === t.id) {
        open.detail = detail;
        open.transfer = detail.transfer;
      }
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
  }

  async function act(fn: (id: string) => Promise<Transfer>, done: string) {
    if (!open || open.busy) return;
    open.busy = true;
    try {
      open.transfer = await fn(open.transfer.id);
      open.confirm = '';
      toast(done);
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    if (open) open.busy = false;
    load();
  }

  async function remove() {
    const o = open;
    if (!o || o.busy) return;
    o.busy = true;
    try {
      await deleteTransfer(o.transfer.id);
      open = null;
      toast('Transfer deleted.');
    } catch (e) {
      toast(errorMessage(e), 'error');
      o.busy = false;
    }
    load();
    refreshVolumes();
  }

  async function quickCopy(t: Transfer) {
    if (await copyText(t.url)) toast('Link copied.');
    else show(t); // the dialog has the link in a field to copy by hand
  }

  // ── Received files ─────────────────────────────────────────────────────
  let saving = $state<{ t: Transfer; files: TransferFile[]; vol: string; dir: string | null; choosing: boolean; busy: boolean; error: string } | null>(
    null,
  );
  const writable = $derived(volumes.list.filter((v) => v.canWrite));
  const volLabel = (id: string) => (id === 'me' ? 'My files' : (findVolume(id)?.name ?? 'Shared space'));
  const defaultDir = (t: Transfer) => `Received/${folderName(t.title)}`;

  function startSave(t: Transfer, files: TransferFile[]) {
    saving = { t, files, vol: 'me', dir: null, choosing: false, busy: false, error: '' };
  }

  async function confirmSave() {
    const sv = saving;
    if (!sv || sv.busy) return;
    const dir = sv.choosing ? sv.dir : defaultDir(sv.t);
    const vol = sv.choosing ? sv.vol : 'me';
    if (dir === null) {
      sv.error = 'Choose the folder to save into.';
      return;
    }
    sv.busy = true;
    sv.error = '';
    try {
      const all = sv.files.length === (inboxes[sv.t.id]?.files.length ?? -1);
      const out = await saveToCloud(sv.t.id, vol, dir, all ? [] : sv.files.map((f) => f.id));
      saving = null;
      toast(`Saved ${plural(out.saved, 'file')} to ${volLabel(out.vol)}${out.dir ? ` / ${out.dir}` : ''}.`);
      refreshVolumes();
    } catch (e) {
      sv.error = errorMessage(e);
      sv.busy = false;
    }
    load();
  }

  let removingFile = $state<{ t: Transfer; f: TransferFile } | null>(null);
  async function confirmRemoveFile() {
    const r = removingFile;
    removingFile = null;
    if (!r) return;
    try {
      await deleteTransferFile(r.t.id, r.f.id);
      toast(`Deleted “${r.f.name}”.`);
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    load();
  }

  // ── Wording ────────────────────────────────────────────────────────────
  function heading(t: Transfer): string {
    return t.title || (t.kind === 'send' ? 'Untitled transfer' : 'File request');
  }
  function summary(t: Transfer): string {
    if (t.kind === 'receive') return t.files === 0 ? 'Nothing received yet' : `${plural(t.files, 'file')} · ${formatBytes(t.size)}`;
    const downloads = t.maxDownloads === null ? plural(t.downloadCount, 'download') : `${t.downloadCount} of ${plural(t.maxDownloads, 'download')}`;
    return `${plural(t.files, 'file')} · ${formatBytes(t.size)} · ${downloads}`;
  }
  function stateText(t: Transfer): string {
    switch (t.status) {
      case 'revoked':
        return t.kind === 'receive' ? 'Closed' : 'Revoked';
      case 'expired':
        return t.kind === 'receive' ? 'Closed' : 'Expired';
      case 'exhausted':
        return 'Limit reached';
      default:
        return `Open · expires ${timeLeft(t.expiresAt)}`;
    }
  }
  function targetText(t: Transfer): string {
    const root = t.targetVol === 'me' ? 'My files' : (t.targetName ?? '');
    return t.targetDir ? `${root} / ${t.targetDir.split('/').join(' / ')}` : root;
  }
  function senders(d: TransferDetail | undefined): string {
    const names = [...new Set((d?.files ?? []).map((f) => f.uploader).filter(Boolean))];
    if (names.length === 0) return '';
    return names.length <= 2 ? `from ${names.join(' and ')}` : `from ${names[0]} and ${names.length - 1} others`;
  }
</script>

<div class="head">
  <div>
    <h1>Transfers</h1>
    <p class="sub">Send files with a link, or collect files from anyone. Kept apart from your cloud: nothing here is in your files until you save it.</p>
  </div>
  <div class="head-actions">
    <Button onclick={() => (requesting = true)}><InboxIcon size={15} />Request files</Button>
    <Button variant="primary" onclick={() => (sending = { cloud: [] })}><SendIcon size={15} />New transfer</Button>
  </div>
</div>

<div class="toolbar">
  <SegmentedControl
    label="Show"
    value={view}
    options={[
      { value: 'inbox', label: waiting > 0 ? `Inbox · ${waiting}` : 'Inbox' },
      { value: 'sent', label: sent.length > 0 ? `Sent · ${sent.length}` : 'Sent' },
    ]}
    onchange={(v) => ((view = v), (chosen = true))}
  />
</div>

{#if transfers === null}
  <section class="panel" aria-busy="true" aria-label="Loading">
    {#each [0, 1, 2] as i (i)}
      <div class="row"><span class="bone tile"></span><span class="bone line"></span></div>
    {/each}
  </section>
{:else if loadError}
  <section class="panel">
    <EmptyState title="Your transfers could not be loaded" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  </section>
{:else if view === 'inbox'}
  {#if received.length === 0}
    <section class="panel">
      <EmptyState
        title="Your inbox is empty"
        text="Create a request link and give it to anyone: what they upload waits here, apart from your files, until you save it into a folder."
      >
        {#snippet icon()}<InboxIcon size={22} />{/snippet}
      </EmptyState>
      <div class="empty-action"><Button variant="primary" onclick={() => (requesting = true)}><InboxIcon size={15} />Request files</Button></div>
    </section>
  {:else}
    {#each received as t (t.id)}
      {@const d = inboxes[t.id]}
      <section class="panel inbox" class:dead={t.status !== 'active'}>
        <header class="card-head">
          <span class="tile" aria-hidden="true"><InboxIcon size={16} /></span>
          <button type="button" class="text" onclick={() => show(t)}>
            <span class="name">
              {heading(t)}
              {#if t.hasPassword}<span class="lock" title="Password protected"><LockIcon size={12} aria-label="Password protected" /></span>{/if}
            </span>
            <span class="summary tabular">{summary(t)}{d && senders(d) ? ` · ${senders(d)}` : ''}</span>
          </button>
          <span class="pill" class:on={t.status === 'active'}>{stateText(t)}</span>
          {#if t.status === 'active' && t.url}
            <button type="button" class="row-action" aria-label="Copy link of {heading(t)}" title="Copy link" onclick={() => quickCopy(t)}>
              <CopyIcon size={15} />
            </button>
          {/if}
          <button type="button" class="row-action" aria-label="Details of {heading(t)}" title="Details" onclick={() => show(t)}>
            <MoreIcon size={15} />
          </button>
        </header>

        {#if !t.inbox}
          <p class="legacy">
            Older request: files land in
            {#if t.targetVol}<a href={folderUrl(t.targetVol, t.targetDir)}>{targetText(t)}</a>{:else}a folder you can no longer write to{/if}.
          </p>
        {:else if d && d.files.length > 0}
          <ul class="files">
            {#each d.files as f (f.id)}
              <li>
                <FileIcon name={f.name} isDir={false} />
                <div class="ftext">
                  <a class="fname" href={transferFileUrl(t.id, f.id)} download>{f.name}</a>
                  <span class="fmeta tabular">
                    {formatBytes(f.size)}{f.uploader ? ` · ${f.uploader}` : ''}{f.createdAt ? ` · ${formatDate(f.createdAt * 1000)}` : ''}
                  </span>
                </div>
                <a class="row-action" href={transferFileUrl(t.id, f.id)} download aria-label="Download {f.name}" title="Download"><DownloadIcon size={15} /></a>
                <button type="button" class="row-action" aria-label="Save {f.name} to my files" title="Save to Files" onclick={() => startSave(t, [f])}>
                  <FolderInputIcon size={15} />
                </button>
                <button type="button" class="row-action danger" aria-label="Delete {f.name}" title="Delete" onclick={() => (removingFile = { t, f })}>
                  <TrashIcon size={15} />
                </button>
              </li>
            {/each}
          </ul>
          {#if d.notes.length > 0}
            <div class="notes">
              {#each d.notes as n, i (i)}
                <blockquote>
                  <p class="pre">{n.note}</p>
                  <footer>{n.uploader || 'Someone'} · {formatDate(n.createdAt * 1000)}</footer>
                </blockquote>
              {/each}
            </div>
          {/if}
          <footer class="card-foot">
            <a class="btn-link" href={transferZipUrl(t.id)} download><DownloadIcon size={15} />Download all</a>
            <Button variant="primary" onclick={() => startSave(t, d.files)}><FolderInputIcon size={15} />Save all to Files</Button>
          </footer>
        {:else if t.status === 'active'}
          <p class="legacy">Waiting for files. Share the link: {t.hasPassword ? 'senders need the password you set.' : 'anyone who has it can send you files.'}</p>
        {/if}
      </section>
    {/each}
  {/if}
{:else if sent.length === 0}
  <section class="panel">
    <EmptyState title="No links sent yet" text="Pick files from your computer or your cloud and share them with a link. You see how often it was used and when it expires.">
      {#snippet icon()}<SendIcon size={22} />{/snippet}
    </EmptyState>
    <div class="empty-action"><Button variant="primary" onclick={() => (sending = { cloud: [] })}><SendIcon size={15} />New transfer</Button></div>
  </section>
{:else}
  <section class="panel">
    <ul>
      {#each sent as t (t.id)}
        <li class="row" class:dead={t.status !== 'active'}>
          <span class="tile" aria-hidden="true"><SendIcon size={16} /></span>
          <button type="button" class="text" onclick={() => show(t)}>
            <span class="name">
              {heading(t)}
              {#if t.hasPassword}<span class="lock" title="Password protected"><LockIcon size={12} aria-label="Password protected" /></span>{/if}
            </span>
            <span class="summary tabular">{summary(t)}</span>
          </button>
          <span class="pill" class:on={t.status === 'active'}>{t.status === 'active' ? `Expires ${timeLeft(t.expiresAt)}` : stateText(t)}</span>
          {#if t.status === 'active' && t.url}
            <button type="button" class="row-action" aria-label="Copy link of {heading(t)}" title="Copy link" onclick={() => quickCopy(t)}>
              <CopyIcon size={15} />
            </button>
          {:else}
            <span class="row-action" aria-hidden="true"></span>
          {/if}
        </li>
      {/each}
    </ul>
  </section>
{/if}

{#if sending}
  <SendDialog cloud={sending.cloud} {maxDays} oncreated={created} onclose={() => (sending = null)} />
{/if}
{#if requesting}
  <ReceiveDialog {maxDays} oncreated={created} onclose={() => (requesting = false)} />
{/if}

{#if saving}
  {@const sv = saving}
  <Dialog title={sv.files.length === 1 && sv.files[0] ? `Save “${sv.files[0].name}”` : `Save ${plural(sv.files.length, 'file')} to Files`} onclose={() => (saving = null)}>
    <div class="save">
      {#if !sv.choosing}
        <p class="target">
          Into <span class="path">{defaultDir(sv.t)}</span> in My files.
          <button type="button" class="link" onclick={() => (sv.choosing = true)}>Choose another folder</button>
        </p>
      {:else}
        {#if writable.length > 1}
          <Select label="Volume" bind:value={sv.vol} options={writable.map((v) => ({ value: v.id, label: volLabel(v.id) }))} onchange={() => (sv.dir = null)} />
        {/if}
        <div class="tree">
          {#key sv.vol}
            <FolderPicker vol={sv.vol} label={volLabel(sv.vol)} bind:selected={sv.dir} startOpen />
          {/key}
        </div>
        <button type="button" class="link" onclick={() => ((sv.choosing = false), (sv.dir = null))}>Use the default folder instead</button>
      {/if}
      <p class="note">The files move out of the inbox. A name already taken in the folder gets a number; nothing is replaced. They count toward that storage from now on.</p>
      {#if sv.error}<p class="error" role="alert">{sv.error}</p>{/if}
    </div>
    {#snippet actions()}
      <Button onclick={() => (saving = null)}>Cancel</Button>
      <Button variant="primary" loading={sv.busy} disabled={sv.choosing && sv.dir === null} onclick={confirmSave}>Save</Button>
    {/snippet}
  </Dialog>
{/if}

{#if removingFile}
  {@const r = removingFile}
  <Dialog size="s" title="Delete “{r.f.name}”?" onclose={() => (removingFile = null)}>
    <p class="note big">It is erased from the inbox at once. It is not in your files, so it does not go to the trash.</p>
    {#snippet actions()}
      <Button onclick={() => (removingFile = null)}>Cancel</Button>
      <Button variant="danger" onclick={confirmRemoveFile}>Delete</Button>
    {/snippet}
  </Dialog>
{/if}

{#if open}
  {@const o = open}
  {@const t = o.transfer}
  <Dialog size="l" title={o.fresh ? (t.kind === 'send' ? 'Your link is ready' : 'Your request link is ready') : heading(t)} onclose={() => (open = null)}>
    <div class="detail">
      {#if t.status === 'active' && t.url}
        <CopyField value={t.url} label="Link" />
        {#if o.fresh}
          <p class="note">
            {t.kind === 'send' ? 'Anyone with this link can download the files' : 'Anyone with this link can send you files'}{t.hasPassword
              ? ', once they type the password.'
              : '.'}
            {t.kind === 'receive' ? ' They arrive in your Transfers inbox.' : ''}
          </p>
        {/if}
      {:else if t.status === 'active'}
        <p class="note">This link still works for those who have it, but the server can no longer show it.</p>
      {/if}

      <dl>
        <dt>Status</dt>
        <dd>{stateText(t)}{t.status === 'active' ? ` (${formatDate(t.expiresAt * 1000)})` : ''}</dd>
        {#if t.kind === 'send'}
          <dt>Downloads</dt>
          <dd class="tabular">{t.maxDownloads === null ? t.downloadCount : `${t.downloadCount} of ${t.maxDownloads}`}</dd>
        {:else}
          <dt>Files go to</dt>
          <dd>
            {#if t.inbox}
              Your Transfers inbox
            {:else if t.targetVol}
              <a href={folderUrl(t.targetVol, t.targetDir)}>{targetText(t)}</a>
            {:else}
              <span class="off">A folder you can no longer write to. The link does not work until you can.</span>
            {/if}
          </dd>
          <dt>Limits</dt>
          <dd class="tabular">{plural(t.maxFiles ?? 0, 'file')} · {formatBytes(t.maxBytes ?? 0)} in total</dd>
        {/if}
        {#if t.hasPassword}
          <dt>Password</dt>
          <dd>Required</dd>
        {/if}
        {#if t.message}
          <dt>Message</dt>
          <dd class="pre">{t.message}</dd>
        {/if}
      </dl>

      {#if t.kind === 'send' && o.detail && o.detail.files.length > 0}
        <div>
          <h3>Files</h3>
          <ul class="dfiles">
            {#each o.detail.files as f (f.id)}
              <li>
                <FileIcon name={f.name} isDir={false} />
                <span class="dname">{f.name}</span>
                <span class="fmeta tabular">{formatBytes(f.size)}</span>
              </li>
            {/each}
          </ul>
        </div>
      {/if}

      <div class="manage">
        {#if t.status !== 'revoked'}
          <Select label="New lifetime" bind:value={o.extendBy} {options} />
          <Button disabled={o.busy} onclick={() => act((id) => extendTransfer(id, Number(o.extendBy)), 'Expiry updated.')}>Set expiry from now</Button>
        {/if}
        <span class="spacer"></span>
        {#if o.confirm === 'revoke'}
          <Button variant="danger" disabled={o.busy} onclick={() => act(revokeTransfer, t.kind === 'send' ? 'Link revoked.' : 'Link closed.')}>
            Yes, {t.kind === 'send' ? 'revoke' : 'close'}
          </Button>
        {:else if o.confirm === 'delete'}
          <Button variant="danger" disabled={o.busy} onclick={remove}>Yes, delete</Button>
        {:else}
          {#if t.status === 'active'}
            <Button variant="ghost" onclick={() => (o.confirm = 'revoke')}>{t.kind === 'send' ? 'Revoke…' : 'Close link…'}</Button>
          {/if}
          <Button variant="ghost" onclick={() => (o.confirm = 'delete')}><TrashIcon size={15} />Delete…</Button>
        {/if}
      </div>
      {#if o.confirm === 'revoke'}
        <p class="note">
          The link stops working at once and cannot be brought back.
          {t.kind === 'send'
            ? 'The copies kept for it are erased; your own files are not touched.'
            : t.inbox
              ? 'What was already received stays in your inbox.'
              : 'Files already received stay in their folder.'}
        </p>
      {:else if o.confirm === 'delete'}
        <p class="note">
          The link stops working and disappears from this list{t.kind === 'send'
            ? ', with the copies kept for it. Your own files are not touched.'
            : t.inbox && t.files > 0
              ? `, and the ${plural(t.files, 'received file')} still in the inbox are erased.`
              : '.'}
        </p>
      {/if}
    </div>
    {#snippet actions()}
      <Button variant={o.fresh ? 'primary' : 'secondary'} onclick={() => (open = null)}>Done</Button>
    {/snippet}
  </Dialog>
{/if}

<style>
  .head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-4);
  }
  .head-actions {
    display: flex;
    flex: none;
    gap: var(--space-2);
  }
  h1 {
    margin: 0;
    font-size: var(--title-size);
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  .sub {
    max-width: 62ch;
    margin: var(--space-1) 0 0;
    color: var(--muted);
  }
  .toolbar {
    display: flex;
    align-items: center;
    gap: var(--space-3);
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
    padding-bottom: var(--space-10);
  }
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .row,
  .card-head {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 60px;
    padding: var(--space-2) var(--space-3) var(--space-2) var(--space-4);
  }
  .row {
    border-bottom: 1px solid var(--border);
    transition: background var(--transition);
  }
  .row:last-child {
    border-bottom: 0;
  }
  li.row:hover {
    background: var(--surface-2);
  }
  .inbox .card-head {
    min-height: 64px;
  }
  .tile {
    display: grid;
    flex: none;
    place-items: center;
    width: 34px;
    height: 34px;
    border-radius: var(--radius);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .dead .tile {
    background: var(--surface-2);
    color: var(--muted);
  }
  .text {
    display: grid;
    flex: 1;
    min-width: 0;
    padding: 0;
    border: 0;
    background: none;
    line-height: 1.35;
    text-align: left;
    cursor: pointer;
  }
  .name,
  .summary {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name {
    font-weight: 600;
  }
  .text:hover .name {
    color: var(--accent);
  }
  .lock {
    display: inline-flex;
    margin-left: var(--space-1);
    color: var(--muted);
    vertical-align: -1px;
  }
  .summary {
    color: var(--muted);
    font-size: 13px;
  }
  .pill {
    flex: none;
    padding: 2px var(--space-3);
    border-radius: 999px;
    background: var(--surface-2);
    color: var(--muted);
    font-size: 12px;
    font-weight: 550;
    white-space: nowrap;
  }
  .pill.on {
    background: color-mix(in srgb, var(--success) 11%, transparent);
    color: color-mix(in srgb, var(--success) 85%, var(--text));
  }
  .row-action {
    display: inline-grid;
    flex: none;
    place-items: center;
    width: 32px;
    height: 32px;
    padding: 0;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
  }
  button.row-action,
  a.row-action {
    cursor: pointer;
  }
  button.row-action:hover,
  a.row-action:hover {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .row-action.danger:hover {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }

  .legacy {
    margin: 0;
    padding: 0 var(--space-4) var(--space-4) calc(var(--space-4) + 34px + var(--space-3));
    color: var(--muted);
  }
  .files {
    border-top: 1px solid var(--border);
  }
  .files li {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 52px;
    padding: var(--space-1) var(--space-3) var(--space-1) var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  .files li:hover {
    background: var(--surface-2);
  }
  .ftext {
    display: grid;
    flex: 1;
    min-width: 0;
    line-height: 1.35;
  }
  .fname {
    overflow: hidden;
    color: var(--text);
    font-weight: 500;
    text-decoration: none;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .fname:hover {
    color: var(--accent);
    text-decoration: underline;
  }
  .fmeta {
    overflow: hidden;
    color: var(--muted);
    font-size: 12px;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .notes {
    display: grid;
    gap: var(--space-2);
    padding: var(--space-3) var(--space-4) 0;
  }
  blockquote {
    margin: 0;
    padding: var(--space-2) var(--space-3);
    border-left: 3px solid var(--accent);
    border-radius: 0 var(--radius-s) var(--radius-s) 0;
    background: var(--surface-2);
  }
  blockquote p {
    margin: 0;
  }
  blockquote footer {
    color: var(--muted);
    font-size: 12px;
  }
  .card-foot {
    display: flex;
    justify-content: flex-end;
    align-items: center;
    gap: var(--space-2);
    padding: var(--space-3) var(--space-4);
  }
  .btn-link {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    height: 36px;
    padding: 0 var(--space-4);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--text);
    font-weight: 550;
    text-decoration: none;
    box-shadow: var(--shadow-sm);
  }
  .btn-link:hover {
    background: var(--surface-2);
  }

  .save {
    display: grid;
    gap: var(--space-3);
    min-width: 0;
  }
  .target {
    margin: 0;
    color: var(--muted);
  }
  .path {
    color: var(--text);
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  .link {
    justify-self: start;
    padding: 0;
    border: 0;
    background: none;
    color: var(--accent);
    font-weight: 500;
    cursor: pointer;
  }
  .target .link {
    display: block;
    margin-top: 2px;
  }
  .link:hover {
    text-decoration: underline;
  }
  .tree {
    height: min(300px, 42dvh);
    padding: var(--space-1);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow-y: auto;
  }

  .detail {
    display: grid;
    gap: var(--space-4);
    min-width: 0;
  }
  dl {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--space-1) var(--space-4);
    margin: 0;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .pre {
    white-space: pre-line;
  }
  h3 {
    margin: 0 0 var(--space-1);
    font-size: 13px;
    font-weight: 600;
  }
  .dfiles {
    display: grid;
    gap: 2px;
    max-height: 168px;
    overflow-y: auto;
  }
  .dfiles li {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    min-height: 36px;
  }
  .dname {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .manage {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2);
    padding-top: var(--space-4);
    border-top: 1px solid var(--border);
  }
  .manage :global(select) {
    height: 36px;
  }
  .spacer {
    flex: 1;
  }
  .off {
    color: var(--warning);
  }
  .note,
  .error {
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  .note.big {
    font-size: inherit;
  }
  .error {
    color: var(--danger);
    font-size: inherit;
  }

  .bone {
    border-radius: var(--radius-s);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  .bone.tile {
    width: 34px;
    height: 34px;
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
    .head {
      flex-direction: column;
    }
    .pill {
      display: none;
    }
    .legacy {
      padding-left: var(--space-4);
    }
    .card-foot {
      flex-wrap: wrap;
    }
  }
</style>
