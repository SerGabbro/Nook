<script lang="ts">
  import { dismissToast, toasts } from '../toast.svelte';
</script>

<div class="host" aria-live="polite">
  {#each toasts as t (t.id)}
    <button type="button" class="toast {t.kind}" onclick={() => dismissToast(t.id)}>{t.text}</button>
  {/each}
</div>

<style>
  .host {
    position: fixed;
    bottom: var(--space-6);
    left: 50%;
    z-index: 40;
    display: grid;
    justify-items: center;
    gap: var(--space-2);
    width: max-content;
    max-width: calc(100vw - 2 * var(--space-4));
    transform: translateX(-50%);
    pointer-events: none;
  }
  .toast {
    padding: var(--space-2) var(--space-4);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--text);
    color: var(--bg);
    box-shadow: var(--shadow-float);
    font-weight: 500;
    text-align: left;
    cursor: pointer;
    pointer-events: auto;
  }
  .error {
    border-color: var(--danger);
    background: var(--danger);
    color: var(--on-accent);
  }
  @media (max-width: 767px) {
    .host {
      bottom: calc(76px + env(safe-area-inset-bottom));
    }
  }
</style>
