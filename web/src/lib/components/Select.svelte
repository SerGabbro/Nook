<script lang="ts">
  // A native <select>: the platform's own keyboard handling and, on phones,
  // its own picker. `label` is the accessible name (there is no visible one).
  let {
    label,
    value = $bindable(''),
    options,
    onchange,
  }: {
    label: string;
    value?: string;
    options: { value: string; label: string }[];
    onchange?: (value: string) => void;
  } = $props();
</script>

<select aria-label={label} bind:value onchange={() => onchange?.(value)}>
  {#each options as o (o.value)}
    <option value={o.value}>{o.label}</option>
  {/each}
</select>

<style>
  select {
    height: 36px;
    max-width: 100%;
    padding: 0 var(--space-2);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    cursor: pointer;
    transition: border-color var(--transition);
  }
  select:hover {
    border-color: var(--border-strong);
  }
  @media (max-width: 767px) {
    /* 16px stops iOS from zooming into focused fields. */
    select {
      height: 40px;
      font-size: 16px;
    }
  }
</style>
