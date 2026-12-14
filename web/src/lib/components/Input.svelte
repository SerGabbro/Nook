<script lang="ts">
  let {
    label,
    value = $bindable(''),
    type = 'text',
    name,
    autocomplete,
    hint = '',
    error = '',
    required = false,
    autofocus = false,
  }: {
    label: string;
    value?: string;
    type?: 'text' | 'password';
    name: string;
    autocomplete?: AutoFill;
    hint?: string;
    error?: string;
    required?: boolean;
    autofocus?: boolean;
  } = $props();

  const id = $props.id();

  function focusOnMount(node: HTMLInputElement) {
    if (autofocus) node.focus();
  }
</script>

<div class="field">
  <label for={id}>{label}</label>
  <input
    {id}
    {name}
    {type}
    {autocomplete}
    {required}
    bind:value
    use:focusOnMount
    aria-invalid={error ? 'true' : undefined}
    aria-describedby={error || hint ? `${id}-note` : undefined}
    autocapitalize="none"
    spellcheck="false"
  />
  {#if error || hint}
    <p id="{id}-note" class="note" class:error={!!error}>{error || hint}</p>
  {/if}
</div>

<style>
  .field {
    display: grid;
    /* The field is as wide as its place allows, never as wide as the browser's default input. */
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space-1);
  }
  label {
    font-weight: 550;
  }
  input {
    height: 38px;
    padding: 0 var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    transition:
      border-color var(--transition),
      box-shadow var(--transition);
  }
  input:hover {
    border-color: var(--border-strong);
  }
  input:focus-visible {
    outline: none;
    border-color: var(--accent);
    box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 20%, transparent);
  }
  input[aria-invalid='true'] {
    border-color: var(--danger);
  }
  .note {
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  .note.error {
    color: var(--danger);
  }
  @media (max-width: 767px) {
    /* 16px stops iOS from zooming into focused fields. */
    input {
      font-size: 16px;
      height: 42px;
    }
  }
</style>
