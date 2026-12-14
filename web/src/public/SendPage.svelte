<script lang="ts">
  import DownloadIcon from '@lucide/svelte/icons/download';
  import AuthCard from '../lib/components/AuthCard.svelte';
  import FileIcon from '../lib/components/FileIcon.svelte';
  import { formatBytes, plural } from '../lib/format';
  import Gate from './Gate.svelte';

  // The page behind a send link: what is on offer, and ways to download it.
  let { token }: { token: string } = $props();

  type Info = { title: string; message: string; expiresAt: number; size: number; files: { id: string; name: string; size: number }[] };
  const base = $derived(`/api/public/t/${encodeURIComponent(token)}`);
  const until = new Intl.DateTimeFormat(undefined, { dateStyle: 'long', timeStyle: 'short' });
</script>

<Gate {base}>
  {#snippet children(info: Info)}
    <AuthCard wide title={info.title || 'Files for you'} subtitle={info.message}>
      <ul>
        {#each info.files as f (f.id)}
          <li>
            <FileIcon name={f.name} isDir={false} />
            <span class="name">{f.name}</span>
            <span class="size tabular">{formatBytes(f.size)}</span>
            <a class="get" href="{base}/files/{f.id}" download aria-label="Download {f.name}" title="Download"><DownloadIcon size={16} /></a>
          </li>
        {/each}
      </ul>
      {#if info.files.length > 1}
        <a class="all" href="{base}/zip" download><DownloadIcon size={16} />Download all</a>
      {:else if info.files[0]}
        <a class="all" href="{base}/files/{info.files[0].id}" download><DownloadIcon size={16} />Download</a>
      {/if}
      <p class="foot tabular">{plural(info.files.length, 'file')} · {formatBytes(info.size)} · available until {until.format(info.expiresAt * 1000)}</p>
    </AuthCard>
  {/snippet}
</Gate>

<style>
  ul {
    display: grid;
    max-height: min(50vh, 420px);
    margin: 0 0 var(--space-4);
    padding: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow-y: auto;
    list-style: none;
  }
  li {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 48px;
    padding: var(--space-1) var(--space-2) var(--space-1) var(--space-3);
    border-bottom: 1px solid var(--border);
  }
  li:last-child {
    border-bottom: 0;
  }
  .name {
    flex: 1;
    min-width: 0;
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  .size {
    flex: none;
    color: var(--muted);
  }
  .get {
    display: inline-grid;
    flex: none;
    place-items: center;
    width: 32px;
    height: 32px;
    border-radius: var(--radius-s);
    color: var(--muted);
    transition:
      background var(--transition),
      color var(--transition);
  }
  .get:hover {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .all {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-2);
    height: 40px;
    border-radius: var(--radius);
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 550;
    text-decoration: none;
    transition: background var(--transition);
  }
  .all:hover {
    background: color-mix(in srgb, var(--accent) 88%, var(--text));
  }
  .foot {
    margin: var(--space-4) 0 0;
    color: var(--muted);
    font-size: 12px;
    text-align: center;
  }
</style>
