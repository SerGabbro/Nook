<script lang="ts">
  import type { Snippet } from 'svelte';

  let { title, text = '', icon }: { title: string; text?: string; icon?: Snippet } = $props();
</script>

<div class="empty">
  {#if icon}
    <div class="icon" aria-hidden="true">{@render icon()}</div>
  {/if}
  <h2>{title}</h2>
  {#if text}<p>{text}</p>{/if}
</div>

<style>
  .empty {
    display: grid;
    justify-items: center;
    gap: var(--space-2);
    padding: var(--space-12) var(--space-6);
    text-align: center;
  }
  .icon {
    display: grid;
    place-items: center;
    width: 52px;
    height: 52px;
    margin-bottom: var(--space-2);
    border: 1px solid color-mix(in srgb, var(--accent) 18%, transparent);
    border-radius: var(--radius-l);
    background: linear-gradient(160deg, color-mix(in srgb, var(--brand-a) 14%, transparent), color-mix(in srgb, var(--brand-b) 10%, transparent));
    color: var(--accent);
  }
  h2 {
    margin: 0;
    font-size: 16px;
    font-weight: 650;
    letter-spacing: -0.01em;
  }
  p {
    margin: 0;
    max-width: 44ch;
    color: var(--muted);
  }
</style>
