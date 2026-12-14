<script lang="ts">
  let {
    kind = 'info',
    text,
    ondismiss,
  }: { kind?: 'info' | 'warning' | 'error'; text: string; ondismiss?: () => void } = $props();
</script>

<div class="banner {kind}" role={kind === 'info' ? 'status' : 'alert'}>
  <span>{text}</span>
  {#if ondismiss}
    <button type="button" onclick={ondismiss}>Dismiss</button>
  {/if}
</div>

<style>
  .banner {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-3);
    padding: var(--space-3) var(--space-4);
    border: 1px solid color-mix(in srgb, var(--accent) 30%, transparent);
    border-radius: var(--radius);
    background: var(--accent-soft);
  }
  .error {
    border-color: color-mix(in srgb, var(--danger) 35%, transparent);
    background: color-mix(in srgb, var(--danger) 10%, transparent);
  }
  .warning {
    border-color: color-mix(in srgb, var(--warning) 40%, transparent);
    background: color-mix(in srgb, var(--warning) 12%, transparent);
  }
  button {
    flex: none;
    padding: 0;
    border: 0;
    background: none;
    color: var(--accent);
    font-weight: 550;
    cursor: pointer;
  }
  .error button {
    color: var(--danger);
  }
</style>
