<script lang="ts" generics="T extends string">
  // One choice out of a few, all visible: radio buttons dressed as a strip,
  // so arrow keys and screen readers work as they do for any radio group.
  let {
    label,
    value,
    options,
    onchange,
  }: { label: string; value: T; options: { value: T; label: string }[]; onchange: (value: T) => void } = $props();

  const name = $props.id();
</script>

<div class="seg" role="radiogroup" aria-label={label}>
  {#each options as o (o.value)}
    <label class:on={o.value === value}>
      <input type="radio" {name} value={o.value} checked={o.value === value} onchange={() => onchange(o.value)} />
      {o.label}
    </label>
  {/each}
</div>

<style>
  .seg {
    display: inline-flex;
    padding: 2px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface-2);
  }
  label {
    position: relative;
    padding: var(--space-1) var(--space-4);
    border-radius: calc(var(--radius) - 3px);
    color: var(--muted);
    font-weight: 550;
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  label.on {
    background: var(--surface);
    color: var(--text);
    box-shadow: 0 1px 2px rgb(0 0 0 / 0.08);
  }
  input {
    position: absolute;
    inset: 0;
    margin: 0;
    opacity: 0;
    cursor: pointer;
  }
  label:has(input:focus-visible) {
    outline: 2px solid var(--accent);
    outline-offset: 1px;
  }
  @media (max-width: 767px) {
    label {
      padding: var(--space-2) var(--space-4);
    }
  }
</style>
