<script lang="ts">
  import SearchIcon from '@lucide/svelte/icons/search';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { errorMessage } from '../../lib/api';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import { downloadUrl, folderUrl, parentPath, searchFiles, type SearchResult } from '../../lib/filesApi';
  import { canOpenInline, formatBytes, formatDate, plural } from '../../lib/format';

  let { q }: { q: string } = $props();

  let results = $state<SearchResult[] | null>(null);
  let truncated = $state(false);
  let error = $state('');
  let token = 0;

  $effect(() => {
    const term = q.trim();
    const mine = ++token;
    error = '';
    if (!term) {
      results = [];
      return;
    }
    results = null;
    searchFiles(term)
      .then((res) => {
        if (mine !== token) return; // a newer search is already running
        results = res.results;
        truncated = res.truncated;
      })
      .catch((e) => {
        if (mine !== token) return;
        results = [];
        error = errorMessage(e);
      });
  });

  // Where a match lives: "Files", "Files / Docs / 2026", "Family / Trips".
  function location(r: SearchResult): string {
    const dir = parentPath(r.path);
    const root = r.vol === 'me' ? 'Files' : r.volName;
    return dir ? `${root} / ${dir.split('/').join(' / ')}` : root;
  }
</script>

<div class="head">
  <h1>Search results</h1>
  {#if results && !error && q.trim()}
    <p class="sub tabular">
      {plural(results.length, 'match', 'matches')} for “{q.trim()}”{truncated ? ' — showing the first 200; refine the search to see the rest.' : ''}
    </p>
  {/if}
</div>

<section class="panel">
  {#if results === null}
    <div aria-busy="true" aria-label="Searching">
      {#each [0, 1, 2, 3] as i (i)}
        <div class="skeleton-row"><span class="bone tile"></span><span class="bone line"></span></div>
      {/each}
    </div>
  {:else if error}
    <EmptyState title="The search did not work" text={error}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if !q.trim()}
    <EmptyState title="Search your files" text="Type part of a file or folder name in the box above.">
      {#snippet icon()}<SearchIcon size={22} />{/snippet}
    </EmptyState>
  {:else if results.length === 0}
    <EmptyState title="No results" text="Nothing has “{q.trim()}” in its name. Search looks at names, not at the contents of files.">
      {#snippet icon()}<SearchIcon size={22} />{/snippet}
    </EmptyState>
  {:else}
    <ul>
      {#each results as r (r.vol + '/' + r.path)}
        <li>
          <FileIcon name={r.name} isDir={r.isDir} />
          <div class="text">
            {#if r.isDir}
              <a class="name" href={folderUrl(r.vol, r.path)}>{r.name}</a>
            {:else if canOpenInline(r.name)}
              <a class="name" href={downloadUrl(r.vol, r.path, true)} target="_blank" rel="noopener">{r.name}</a>
            {:else}
              <a class="name" href={downloadUrl(r.vol, r.path)} download>{r.name}</a>
            {/if}
            <a class="where" href={folderUrl(r.vol, parentPath(r.path))}>{location(r)}</a>
          </div>
          <span class="meta tabular">{r.isDir ? '' : formatBytes(r.size)}</span>
          <span class="meta date tabular">{formatDate(r.mtime)}</span>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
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
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }
  li {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 52px;
    padding: var(--space-2) var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  li:last-child {
    border-bottom: 0;
  }
  li:hover {
    background: var(--surface-2);
  }
  .text {
    display: grid;
    flex: 1;
    min-width: 0;
    line-height: 1.35;
  }
  .name,
  .where {
    overflow: hidden;
    text-decoration: none;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name {
    color: var(--text);
    font-weight: 500;
  }
  .where {
    color: var(--muted);
    font-size: 12px;
  }
  .name:hover,
  .where:hover {
    color: var(--accent);
    text-decoration: underline;
  }
  .meta {
    flex: none;
    width: 90px;
    color: var(--muted);
    text-align: right;
    white-space: nowrap;
  }
  .meta.date {
    width: 150px;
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
    .meta {
      display: none;
    }
  }
</style>
