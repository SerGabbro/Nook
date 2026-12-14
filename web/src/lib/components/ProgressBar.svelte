<script lang="ts">
  // A thin bar in the brand gradient; red from 90% on, where it matters.
  // limit: max is a real limit (a quota, the disk), not just a scale.
  let { value, max, label, limit = true }: { value: number; max: number; label: string; limit?: boolean } = $props();
  const high = $derived(limit && max > 0 && value / max >= 0.9);
</script>

<progress max={max || 1} value={max ? value : 1} aria-label={label} class:high></progress>

<style>
  progress {
    display: block;
    width: 100%;
    height: 6px;
    border: 0;
    border-radius: 3px;
    background: var(--surface-2);
    appearance: none;
    overflow: hidden;
  }
  progress::-webkit-progress-bar {
    background: var(--surface-2);
  }
  progress::-webkit-progress-value {
    border-radius: 3px;
    background: var(--brand-gradient);
    transition: width var(--transition);
  }
  progress::-moz-progress-bar {
    border-radius: 3px;
    background: var(--brand-gradient);
  }
  progress.high::-webkit-progress-value {
    background: var(--danger);
  }
  progress.high::-moz-progress-bar {
    background: var(--danger);
  }
</style>
