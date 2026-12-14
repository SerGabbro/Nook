<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    variant = 'secondary',
    type = 'button',
    disabled = false,
    loading = false,
    block = false,
    onclick,
    children,
  }: {
    variant?: 'primary' | 'secondary' | 'ghost' | 'danger';
    type?: 'button' | 'submit';
    disabled?: boolean;
    loading?: boolean;
    block?: boolean;
    onclick?: (e: MouseEvent) => void;
    children: Snippet;
  } = $props();
</script>

<button class="btn {variant}" class:block {type} disabled={disabled || loading} aria-busy={loading} {onclick}>
  {@render children()}
</button>

<style>
  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-2);
    height: 36px;
    padding: 0 var(--space-4);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--text);
    font-weight: 550;
    white-space: nowrap;
    box-shadow: var(--shadow-sm);
    cursor: pointer;
    transition:
      background var(--transition),
      border-color var(--transition),
      opacity var(--transition),
      transform var(--transition);
  }
  .btn:active:not(:disabled) {
    transform: translateY(1px);
  }
  .btn:hover:not(:disabled) {
    border-color: var(--border-strong);
    background: var(--surface-2);
  }
  .btn:disabled {
    opacity: 0.55;
    cursor: default;
  }
  .block {
    width: 100%;
  }
  .primary {
    background: var(--accent);
    border-color: transparent;
    color: var(--on-accent);
    font-weight: 600;
    box-shadow:
      0 1px 2px rgb(16 18 40 / 0.14),
      inset 0 1px 0 rgb(255 255 255 / 0.14);
  }
  .primary:hover:not(:disabled) {
    border-color: transparent;
    background: color-mix(in srgb, var(--accent) 88%, var(--text));
  }
  .ghost {
    border-color: transparent;
    background: transparent;
    box-shadow: none;
  }
  .ghost:hover:not(:disabled) {
    border-color: transparent;
  }
  .danger {
    background: var(--danger);
    border-color: var(--danger);
    color: var(--on-accent);
  }
  .danger:hover:not(:disabled) {
    border-color: var(--danger);
    background: color-mix(in srgb, var(--danger) 88%, var(--text));
  }
</style>
