<script lang="ts">
  import CheckIcon from '@lucide/svelte/icons/check';
  import XIcon from '@lucide/svelte/icons/x';
  import { api, ApiError, errorMessage } from '../lib/api';
  import { cancelHandle, newHandle, sendFile, type UploadHandle } from '../lib/chunked';
  import AuthCard from '../lib/components/AuthCard.svelte';
  import Button from '../lib/components/Button.svelte';
  import Dropzone from '../lib/components/Dropzone.svelte';
  import FileIcon from '../lib/components/FileIcon.svelte';
  import Input from '../lib/components/Input.svelte';
  import ProgressBar from '../lib/components/ProgressBar.svelte';
  import TextArea from '../lib/components/TextArea.svelte';
  import type { Picked } from '../lib/dropfiles';
  import { formatBytes, plural } from '../lib/format';
  import Gate from './Gate.svelte';

  // The page behind a receive link: choose files, send them, done. It shows
  // nothing about what anyone else has sent.
  let { token }: { token: string } = $props();

  type Info = { title: string; expiresAt: number; filesLeft: number; bytesLeft: number; maxFileBytes: number };
  const base = $derived(`/api/public/r/${encodeURIComponent(token)}`);

  type Item = { key: number; name: string; size: number; sent: number; status: 'waiting' | 'sending' | 'sent' | 'failed'; error: string };
  // Files and upload handles are kept out of the reactive state.
  const work = new Map<number, { file: File; handle: UploadHandle }>();
  let nextKey = 1;

  let items = $state<Item[]>([]);
  let uploader = $state('');
  let note = $state('');
  let phase = $state<'choosing' | 'sending' | 'done'>('choosing');
  let error = $state('');

  const pending = $derived(items.filter((i) => i.status !== 'sent'));
  const sentCount = $derived(items.filter((i) => i.status === 'sent').length);
  const totalBytes = $derived(items.reduce((n, i) => n + i.size, 0));
  const sentBytes = $derived(items.reduce((n, i) => n + i.sent, 0));

  function add(files: Picked[]) {
    error = '';
    for (const { file, rel } of files) {
      const key = nextKey++;
      work.set(key, { file, handle: newHandle() });
      items.push({ key, name: rel, size: file.size, sent: 0, status: 'waiting', error: '' });
    }
  }

  function remove(item: Item) {
    const w = work.get(item.key);
    if (w) cancelHandle(`${base}/uploads`, w.handle);
    work.delete(item.key);
    items = items.filter((i) => i.key !== item.key);
  }

  function problems(info: Info): string {
    const waiting = pending.length;
    if (waiting > info.filesLeft) {
      return info.filesLeft === 0 ? 'This link cannot accept more files.' : `This link accepts ${plural(info.filesLeft, 'more file')}. Remove some to continue.`;
    }
    const tooBig = pending.find((i) => i.size > info.maxFileBytes);
    if (tooBig) return `“${tooBig.name}” is larger than the ${formatBytes(info.maxFileBytes)} allowed per file.`;
    const bytes = pending.reduce((n, i) => n + i.size, 0);
    if (bytes > info.bytesLeft) return `These files are ${formatBytes(bytes)}, but this link has room for ${formatBytes(info.bytesLeft)}.`;
    return '';
  }

  async function send(info: Info, reload: () => void) {
    if (phase === 'sending' || pending.length === 0) return;
    error = problems(info);
    if (error) return;
    phase = 'sending';
    for (const item of items) {
      const w = work.get(item.key);
      if (item.status === 'sent' || !w) continue;
      item.status = 'sending';
      item.error = '';
      try {
        w.handle = newHandle();
        const id = await sendFile(`${base}/uploads`, w.file, {}, w.handle, (sent) => (item.sent = sent));
        if (id === null) continue; // removed while it was going
        await api('POST', `${base}/files`, { uploadId: id, name: item.name, uploader });
        item.sent = item.size;
        item.status = 'sent';
        work.delete(item.key);
      } catch (e) {
        item.status = 'failed';
        item.sent = 0;
        item.error = errorMessage(e);
        // The link itself stopped working: no point in trying the rest.
        if (e instanceof ApiError && (e.status === 404 || e.status === 401) && e.code !== 'not_found') {
          reload();
          return;
        }
      }
    }
    if (items.some((i) => i.status === 'failed')) {
      phase = 'choosing';
      error = 'Some files could not be sent. You can try again.';
      reload(); // how much room is left may have changed
      return;
    }
    if (note.trim()) {
      try {
        await api('POST', `${base}/note`, { uploader, note });
      } catch {
        // The files are what matters; a lost note is not worth alarming anyone.
      }
    }
    phase = 'done';
  }

  function again(reload: () => void) {
    items = [];
    note = '';
    error = '';
    phase = 'choosing';
    reload();
  }

  // Warn before closing the tab while files are still on their way.
  window.addEventListener('beforeunload', (e) => {
    if (phase === 'sending') e.preventDefault();
  });
</script>

<Gate {base}>
  {#snippet children(info: Info, reload: () => void)}
    {#if phase === 'done'}
      <AuthCard wide title="Thank you" subtitle="{plural(sentCount, 'file')} sent for “{info.title}”. You can close this page.">
        <Button block onclick={() => again(reload)}>Send more files</Button>
      </AuthCard>
    {:else}
      <AuthCard wide title={info.title} subtitle="You have been asked to send files. Choose them below.">
        <form
          onsubmit={(e) => {
            e.preventDefault();
            send(info, reload);
          }}
        >
          {#if phase === 'choosing'}
            <Dropzone onfiles={add} />
          {/if}
          {#if items.length > 0}
            <ul aria-label="Files to send">
              {#each items as item (item.key)}
                <li>
                  <FileIcon name={item.name} isDir={false} />
                  <div class="text">
                    <span class="name">{item.name}</span>
                    {#if item.status === 'sending'}
                      <ProgressBar value={item.sent} max={item.size} label="Progress of {item.name}" />
                    {:else if item.status === 'failed'}
                      <span class="err">{item.error}</span>
                    {/if}
                  </div>
                  <span class="size tabular">{formatBytes(item.size)}</span>
                  {#if item.status === 'sent'}
                    <span class="ok" title="Sent"><CheckIcon size={15} aria-label="Sent" /></span>
                  {:else if phase === 'choosing'}
                    <button type="button" class="remove" aria-label="Remove {item.name}" title="Remove" onclick={() => remove(item)}><XIcon size={14} /></button>
                  {:else}
                    <span class="remove" aria-hidden="true"></span>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
          {#if phase === 'choosing'}
            <Input label="Your name (optional)" name="uploader" autocomplete="name" bind:value={uploader} />
            <TextArea label="Note (optional)" name="note" bind:value={note} rows={2} maxlength={2000} />
          {:else}
            <p class="status tabular" role="status">Sending: {formatBytes(sentBytes)} of {formatBytes(totalBytes)}. Keep this page open.</p>
          {/if}
          {#if error}<p class="error" role="alert">{error}</p>{/if}
          <Button type="submit" variant="primary" block loading={phase === 'sending'} disabled={pending.length === 0}>
            {pending.length > 0 ? `Send ${plural(pending.length, 'file')}` : 'Send files'}
          </Button>
        </form>
        <p class="foot tabular">
          Room for {plural(info.filesLeft, 'more file')}, {formatBytes(info.bytesLeft)} in total. Only the person who asked sees what you send.
        </p>
      </AuthCard>
    {/if}
  {/snippet}
</Gate>

<style>
  form {
    display: grid;
    gap: var(--space-4);
    min-width: 0;
  }
  ul {
    display: grid;
    max-height: min(40vh, 320px);
    margin: 0;
    padding: 0;
    overflow-y: auto;
    list-style: none;
  }
  li {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 44px;
  }
  .text {
    display: grid;
    flex: 1;
    gap: var(--space-1);
    min-width: 0;
  }
  .name {
    overflow: hidden;
    font-weight: 500;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .err {
    color: var(--danger);
    font-size: 12px;
  }
  .size {
    flex: none;
    color: var(--muted);
  }
  .remove,
  .ok {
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
  }
  button.remove {
    cursor: pointer;
  }
  button.remove:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .ok {
    color: var(--success);
  }
  .status,
  .error,
  .foot {
    margin: 0;
    color: var(--muted);
  }
  .error {
    color: var(--danger);
  }
  .foot {
    margin-top: var(--space-4);
    font-size: 12px;
    text-align: center;
  }
</style>
