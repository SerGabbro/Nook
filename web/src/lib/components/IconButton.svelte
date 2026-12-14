<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    onclick,
    expanded,
    children,
  }: {
    /** Accessible name; also shown as the tooltip. */
    label: string;
    onclick?: (e: MouseEvent) => void;
    expanded?: boolean;
    children: Snippet;
  } = $props();
</script>

<button type="button" class="icon-btn" aria-label={label} title={label} aria-expanded={expanded} {onclick}>
  {@render children()}
</button>

<style>
  .icon-btn {
    display: inline-grid;
    place-items: center;
    width: 34px;
    height: 34px;
    padding: 0;
    border: 0;
    border-radius: var(--radius);
    background: transparent;
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  .icon-btn:hover {
    background: var(--surface-2);
    color: var(--text);
  }
</style>
