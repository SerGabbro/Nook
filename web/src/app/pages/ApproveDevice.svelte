<script lang="ts">
  import CheckIcon from '@lucide/svelte/icons/check';
  import LaptopIcon from '@lucide/svelte/icons/laptop';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { ApiError, errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import { navigate } from '../../lib/router.svelte';
  import { approveEnrollment, cancelEnrollment, getEnrollment, type Enrollment } from '../../lib/syncApi';

  // Where "nook-sync up" sends the user: confirm that the device asking to
  // connect is the one in front of them. The same code is on both screens,
  // so nobody can talk them into approving somebody else's device.
  let { code }: { code: string } = $props();

  let phase = $state<'loading' | 'asking' | 'connected' | 'cancelled' | 'gone' | 'failed'>('loading');
  let info = $state<Enrollment>();
  let error = $state('');
  let busy = $state(false);

  $effect(() => {
    phase = 'loading';
    getEnrollment(code)
      .then((e) => {
        info = e;
        phase = 'asking';
      })
      .catch((e) => {
        error = errorMessage(e);
        phase = e instanceof ApiError && e.status === 404 ? 'gone' : 'failed';
      });
  });

  async function answer(connect: boolean) {
    if (busy) return;
    busy = true;
    error = '';
    try {
      await (connect ? approveEnrollment(code) : cancelEnrollment(code));
      phase = connect ? 'connected' : 'cancelled';
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) phase = 'gone';
      else error = errorMessage(e);
    }
    busy = false;
  }
</script>

<section class="panel">
  {#if phase === 'asking' && info}
    <div class="ask">
      <span class="icon" aria-hidden="true"><LaptopIcon size={22} /></span>
      <h1>Connect this device?</h1>
      <p class="device"><strong>{info.name}</strong> <span class="muted">· {info.platform}{info.version ? ` · nook-sync ${info.version}` : ''}</span></p>
      <p class="code tabular" aria-label="Code">{info.code}</p>
      <p class="muted">
        Check that this is the code shown in the terminal where you ran <code>nook-sync up</code>. The device will be able to sync the folders
        you choose for it, as you.
      </p>
      <p class="muted">If you did not just start this yourself, cancel.</p>
      {#if error}<p class="error" role="alert">{error}</p>{/if}
      <div class="actions">
        <Button disabled={busy} onclick={() => answer(false)}>Cancel</Button>
        <Button variant="primary" loading={busy} onclick={() => answer(true)}>Connect device</Button>
      </div>
    </div>
  {:else if phase === 'connected'}
    <EmptyState title="Device connected" text="{info?.name ?? 'The device'} is now linked to your account. Choose which folders it should sync.">
      {#snippet icon()}<CheckIcon size={22} />{/snippet}
    </EmptyState>
    <div class="after"><Button variant="primary" onclick={() => navigate('/sync')}>Choose folders</Button></div>
  {:else if phase === 'cancelled'}
    <EmptyState title="Not connected" text="The request was cancelled. Nothing was given access." />
  {:else if phase === 'gone'}
    <EmptyState title="This code is not valid any more" text="Codes last ten minutes and work once. Run nook-sync up again on the device to get a new one.">
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if phase === 'failed'}
    <EmptyState title="The request could not be loaded" text={error}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {/if}
</section>

<style>
  .panel {
    max-width: 520px;
    margin: var(--space-6) auto 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
  }
  .ask {
    display: grid;
    justify-items: center;
    gap: var(--space-3);
    padding: var(--space-8) var(--space-6);
    text-align: center;
  }
  .icon {
    display: grid;
    place-items: center;
    width: 48px;
    height: 48px;
    border-radius: var(--radius-l);
    background: var(--accent-soft);
    color: var(--accent);
  }
  h1 {
    margin: 0;
    font-size: var(--title-size);
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  p {
    margin: 0;
    max-width: 44ch;
  }
  .device {
    overflow-wrap: anywhere;
  }
  .muted {
    color: var(--muted);
  }
  .code {
    padding: var(--space-2) var(--space-5);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface-2);
    font-size: 24px;
    font-weight: 650;
    letter-spacing: 0.12em;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 12px;
  }
  .error {
    color: var(--danger);
  }
  .actions {
    display: flex;
    gap: var(--space-2);
    margin-top: var(--space-2);
  }
  .after {
    display: grid;
    justify-items: center;
    padding-bottom: var(--space-8);
  }
</style>
