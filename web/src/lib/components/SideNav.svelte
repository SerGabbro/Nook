<script lang="ts">
  import type { Component } from 'svelte';

  // The sections of a page (Admin, Settings), each with its own address: a
  // column beside the content on a wide screen, a scrolling strip above it on
  // a narrow one. Plain links, so Back and reload do what they should.
  let {
    label,
    items,
    current,
  }: { label: string; items: { href: string; label: string; icon: Component<{ size?: number | string }> }[]; current: string | undefined } = $props();
</script>

<nav class="subnav" aria-label={label}>
  {#each items as s (s.href)}
    <a href={s.href} aria-current={s.href === current ? 'page' : undefined}><s.icon size={16} /><span>{s.label}</span></a>
  {/each}
</nav>

<style>
  .subnav {
    position: sticky;
    top: calc(60px + var(--space-6));
    display: grid;
    gap: 2px;
  }
  a {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    height: 36px;
    padding: 0 var(--space-3);
    border-radius: var(--radius-s);
    color: var(--muted);
    font-weight: 500;
    text-decoration: none;
    transition:
      background var(--transition),
      color var(--transition);
  }
  a:hover {
    background: color-mix(in srgb, var(--text) 5%, transparent);
    color: var(--text);
  }
  a[aria-current='page'] {
    background: var(--surface);
    color: var(--text);
    font-weight: 600;
    box-shadow:
      var(--shadow-sm),
      inset 0 0 0 1px var(--border);
  }
  a[aria-current='page'] :global(svg) {
    color: var(--accent);
  }
  @media (max-width: 1023px) {
    .subnav {
      position: static;
      display: flex;
      gap: var(--space-1);
      overflow-x: auto;
      padding-bottom: var(--space-1);
    }
    a {
      flex: none;
    }
  }
</style>
