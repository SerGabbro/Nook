<script lang="ts">
  let {
    label,
    value = $bindable(''),
    name,
    rows = 3,
    maxlength,
    hint = '',
  }: { label: string; value?: string; name: string; rows?: number; maxlength?: number; hint?: string } = $props();

  const id = $props.id();
</script>

<div class="field">
  <label for={id}>{label}</label>
  <textarea {id} {name} {rows} {maxlength} bind:value aria-describedby={hint ? `${id}-note` : undefined}></textarea>
  {#if hint}<p id="{id}-note" class="note">{hint}</p>{/if}
</div>

<style>
  .field {
    display: grid;
    gap: var(--space-1);
  }
  label {
    font-weight: 550;
  }
  textarea {
    min-height: 64px;
    padding: var(--space-2) var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    line-height: 1.45;
    resize: vertical;
    transition: border-color var(--transition);
  }
  textarea:hover {
    border-color: color-mix(in srgb, var(--border) 60%, var(--muted));
  }
  textarea:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -1px;
    border-color: var(--accent);
  }
  .note {
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  @media (max-width: 767px) {
    /* 16px stops iOS from zooming into focused fields. */
    textarea {
      font-size: 16px;
    }
  }
</style>
