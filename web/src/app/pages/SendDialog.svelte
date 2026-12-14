<script lang="ts">
  import XIcon from '@lucide/svelte/icons/x';
  import { onDestroy } from 'svelte';
  import { errorMessage } from '../../lib/api';
  import { cancelHandle, newHandle, sendFile, type UploadHandle } from '../../lib/chunked';
  import Button from '../../lib/components/Button.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import Dropzone from '../../lib/components/Dropzone.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import Input from '../../lib/components/Input.svelte';
  import ProgressBar from '../../lib/components/ProgressBar.svelte';
  import Select from '../../lib/components/Select.svelte';
  import TextArea from '../../lib/components/TextArea.svelte';
  import type { Picked } from '../../lib/dropfiles';
  import { formatBytes, plural } from '../../lib/format';
  import { createSend, lifetimes, type CloudPick, type Transfer } from '../../lib/transfersApi.svelte';

  // "New transfer": pick files from this computer and/or start from files
  // chosen in the cloud, set the options, get a link.
  let {
    cloud: initialCloud = [],
    maxDays,
    oncreated,
    onclose,
  }: { cloud?: CloudPick[]; maxDays: number; oncreated: (t: Transfer) => void; onclose: () => void } = $props();

  const BASE = '/api/uploads';
  type Local = { key: number; name: string; size: number; sent: number; uploadId: string | null };
  // Files and upload handles are kept out of the reactive state.
  const work = new Map<number, { file: File; handle: UploadHandle }>();
  let nextKey = 1;

  // svelte-ignore state_referenced_locally
  let cloud = $state<CloudPick[]>([...initialCloud]);
  let local = $state<Local[]>([]);
  let title = $state('');
  let message = $state('');
  const options = $derived(lifetimes(maxDays));
  // svelte-ignore state_referenced_locally
  let expiresIn = $state(options.find((o) => o.value === '604800')?.value ?? options.at(-1)?.value ?? '3600');
  let password = $state('');
  let limit = $state('');
  let busy = $state(false);
  let error = $state('');

  const count = $derived(cloud.length + local.length);
  const localBytes = $derived(local.reduce((n, f) => n + f.size, 0));
  const sentBytes = $derived(local.reduce((n, f) => n + f.sent, 0));

  function add(files: Picked[]) {
    for (const { file, rel } of files) {
      const key = nextKey++;
      work.set(key, { file, handle: newHandle() });
      local.push({ key, name: rel, size: file.size, sent: 0, uploadId: null });
    }
  }

  function removeLocal(f: Local) {
    const w = work.get(f.key);
    if (w) cancelHandle(BASE, w.handle);
    work.delete(f.key);
    local = local.filter((x) => x.key !== f.key);
  }

  async function create(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    error = '';
    const maxDownloads = limit.trim() === '' ? null : Number(limit.trim());
    if (count === 0) {
      error = 'Add at least one file.';
      return;
    }
    if (maxDownloads !== null && (!Number.isInteger(maxDownloads) || maxDownloads < 1)) {
      error = 'The download limit must be a whole number, or empty for no limit.';
      return;
    }
    busy = true;
    try {
      // Files already uploaded by an earlier attempt are not sent again.
      for (const f of local) {
        const w = work.get(f.key);
        if (f.uploadId || !w) continue;
        f.uploadId = await sendFile(BASE, w.file, {}, w.handle, (sent) => (f.sent = sent));
        if (f.uploadId === null) return; // canceled: the dialog is closing
        f.sent = f.size;
      }
      const created = await createSend({
        title,
        message,
        expiresIn: Number(expiresIn),
        password,
        maxDownloads,
        uploads: local.map((f) => ({ uploadId: f.uploadId!, name: f.name })),
        cloud: cloud.map((c) => ({ vol: c.vol, path: c.path })),
      });
      work.clear(); // the server has taken the uploads: nothing to cancel any more
      oncreated(created);
    } catch (err) {
      error = errorMessage(err);
    } finally {
      busy = false;
    }
  }

  // Closing the dialog frees whatever was uploaded for a link that was never made.
  onDestroy(() => {
    for (const w of work.values()) cancelHandle(BASE, w.handle);
  });
</script>

<Dialog size="l" title="New transfer" {onclose}>
  <form id="send-form" onsubmit={create}>
    {#if !busy}
      <Dropzone onfiles={add} hint="or click to choose from this computer" />
    {/if}
    {#if count > 0}
      <ul class="files" aria-label="Files to send">
        {#each cloud as c, i (c.vol + '/' + c.path)}
          <li>
            <FileIcon name={c.name} isDir={c.isDir} />
            <span class="name">{c.name}</span>
            <span class="meta">{c.isDir ? 'folder, from your files' : 'from your files'}</span>
            {#if !busy}
              <button type="button" class="remove" aria-label="Remove {c.name}" title="Remove" onclick={() => cloud.splice(i, 1)}><XIcon size={14} /></button>
            {/if}
          </li>
        {/each}
        {#each local as f (f.key)}
          <li>
            <FileIcon name={f.name} isDir={false} />
            <span class="name">{f.name}</span>
            <span class="meta tabular">{formatBytes(f.size)}</span>
            {#if !busy}
              <button type="button" class="remove" aria-label="Remove {f.name}" title="Remove" onclick={() => removeLocal(f)}><XIcon size={14} /></button>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
    {#if busy}
      <div class="progress" role="status">
        <ProgressBar value={sentBytes} max={localBytes} label="Upload progress" />
        <span class="tabular">
          {localBytes > 0 && sentBytes < localBytes ? `Uploading: ${formatBytes(sentBytes)} of ${formatBytes(localBytes)}` : 'Creating the link…'}
        </span>
      </div>
    {:else}
      <Input label="Title (optional)" name="transfer-title" bind:value={title} />
      <TextArea label="Message (optional)" name="transfer-message" bind:value={message} rows={2} maxlength={2000} />
      <div class="pair">
        <div class="labelled">
          <span class="label">Expires after</span>
          <Select label="Expires after" bind:value={expiresIn} {options} />
        </div>
        <Input label="Download limit" name="transfer-limit" bind:value={limit} hint="Empty for no limit." />
      </div>
      <Input
        label="Password (optional)"
        name="transfer-password"
        type="password"
        autocomplete="new-password"
        bind:value={password}
        hint="Whoever opens the link must type it. Send it to them separately."
      />
      {#if limit.trim()}
        <p class="note">Each file downloaded on its own counts as one download, and so does “Download all”.</p>
      {/if}
    {/if}
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <Button onclick={onclose}>Cancel</Button>
    <Button variant="primary" loading={busy} disabled={count === 0} onclick={() => (document.getElementById('send-form') as HTMLFormElement).requestSubmit()}>
      {count > 0 ? `Create link for ${plural(count, 'item')}` : 'Create link'}
    </Button>
  {/snippet}
</Dialog>

<style>
  form {
    display: grid;
    gap: var(--space-4);
    min-width: 0;
  }
  .files {
    display: grid;
    gap: 2px;
    max-height: 168px;
    margin: 0;
    padding: 0;
    overflow-y: auto;
    list-style: none;
  }
  li {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    min-width: 0;
    min-height: 36px;
  }
  .name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    font-weight: 500;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .meta {
    flex: none;
    color: var(--muted);
    font-size: 12px;
  }
  .remove {
    display: inline-grid;
    flex: none;
    place-items: center;
    width: 26px;
    height: 26px;
    padding: 0;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    cursor: pointer;
  }
  .remove:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .pair {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: var(--space-3);
    align-items: start;
  }
  .labelled {
    display: grid;
    gap: var(--space-1);
  }
  .labelled :global(select) {
    height: 36px;
  }
  .label {
    font-weight: 550;
  }
  .progress {
    display: grid;
    gap: var(--space-2);
    color: var(--muted);
  }
  .note,
  .error {
    margin: 0;
    font-size: 12px;
    color: var(--muted);
  }
  .error {
    font-size: inherit;
    color: var(--danger);
  }
  @media (max-width: 767px) {
    .labelled :global(select) {
      height: 42px;
    }
  }
</style>
