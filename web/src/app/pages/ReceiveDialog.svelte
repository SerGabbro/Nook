<script lang="ts">
  import { errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import Input from '../../lib/components/Input.svelte';
  import Select from '../../lib/components/Select.svelte';
  import { createReceive, lifetimes, type Transfer } from '../../lib/transfersApi.svelte';

  // "Request files": a link where others upload files into my inbox.
  let { maxDays, oncreated, onclose }: { maxDays: number; oncreated: (t: Transfer) => void; onclose: () => void } = $props();

  const GB = 1024 ** 3;
  let title = $state('');
  const options = $derived(lifetimes(maxDays));
  // svelte-ignore state_referenced_locally
  let expiresIn = $state(options.find((o) => o.value === '604800')?.value ?? options.at(-1)?.value ?? '3600');
  let password = $state('');
  let maxGB = $state('2');
  let maxFiles = $state('100');
  let busy = $state(false);
  let error = $state('');

  async function create(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    const bytes = Math.round(Number(maxGB.trim().replace(',', '.')) * GB);
    const files = Number(maxFiles.trim());
    if (!title.trim()) {
      error = 'Give the request a title, so people know what to send.';
      return;
    }
    if (!Number.isFinite(bytes) || bytes < 1 || !Number.isInteger(files) || files < 1) {
      error = 'The limits must be positive numbers.';
      return;
    }
    busy = true;
    error = '';
    try {
      oncreated(
        await createReceive({
          title,
          expiresIn: Number(expiresIn),
          password,
          maxBytes: bytes,
          maxFiles: files,
        }),
      );
    } catch (err) {
      error = errorMessage(err);
      busy = false;
    }
  }
</script>

<Dialog title="Request files" {onclose}>
  <form id="receive-form" onsubmit={create}>
    <Input label="Title" name="request-title" bind:value={title} hint="Shown to the people you send the link to." required autofocus />

    <div class="pair">
      <div class="labelled">
        <span class="label">Expires after</span>
        <Select label="Expires after" bind:value={expiresIn} {options} />
      </div>
      <Input label="Total size limit (GB)" name="request-bytes" bind:value={maxGB} />
    </div>
    <div class="pair">
      <Input label="File limit" name="request-files" bind:value={maxFiles} />
      <Input label="Password (optional)" name="request-password" type="password" autocomplete="new-password" bind:value={password} />
    </div>
    <p class="note">
      What people send waits in your Transfers inbox, apart from your files and outside your storage limit. Save what you want to keep into a
      folder. Senders cannot see each other’s files.
    </p>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  </form>
  {#snippet actions()}
    <Button onclick={onclose}>Cancel</Button>
    <Button variant="primary" loading={busy} onclick={() => (document.getElementById('receive-form') as HTMLFormElement).requestSubmit()}>
      Create link
    </Button>
  {/snippet}
</Dialog>

<style>
  form {
    display: grid;
    gap: var(--space-4);
    min-width: 0;
  }
  .labelled {
    display: grid;
    gap: var(--space-1);
    min-width: 0;
  }
  .labelled :global(select) {
    height: 36px;
  }
  .label {
    font-weight: 550;
  }
  .pair {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: var(--space-3);
    align-items: start;
  }
  .note,
  .error {
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  .error {
    color: var(--danger);
    font-size: inherit;
  }
  @media (max-width: 767px) {
    .labelled :global(select) {
      height: 42px;
    }
  }
</style>
