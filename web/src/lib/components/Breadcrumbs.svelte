<script lang="ts">
  import ChevronIcon from '@lucide/svelte/icons/chevron-right';
  import { encodePath } from '../filesApi';

  let { root, base, path }: { root: string; base: string; path: string } = $props();

  const crumbs = $derived.by(() => {
    const parts = path ? path.split('/') : [];
    return parts.map((name, i) => ({ name, href: `${base}/${encodePath(parts.slice(0, i + 1).join('/'))}` }));
  });
</script>

<nav class="crumbs" aria-label="Folder path">
  {#if crumbs.length === 0}
    <h1>{root}</h1>
  {:else}
    <a href={base}>{root}</a>
    {#each crumbs as crumb, i (crumb.href)}
      <ChevronIcon size={14} aria-hidden="true" />
      {#if i === crumbs.length - 1}
        <h1>{crumb.name}</h1>
      {:else}
        <a href={crumb.href}>{crumb.name}</a>
      {/if}
    {/each}
  {/if}
</nav>

<style>
  .crumbs {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space-1);
    min-width: 0;
    color: var(--muted);
    font-size: 18px;
    letter-spacing: -0.01em;
  }
  a {
    padding: 0 var(--space-1);
    border-radius: var(--radius-s);
    color: var(--muted);
    font-weight: 550;
    text-decoration: none;
  }
  a:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  h1 {
    margin: 0;
    padding: 0 var(--space-1);
    color: var(--text);
    font-size: inherit;
    font-weight: 650;
    overflow-wrap: anywhere;
  }
</style>
