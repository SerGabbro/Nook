<script lang="ts">
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import HistoryIcon from '@lucide/svelte/icons/history';
  import { listAudit, type AuditEntry } from '../lib/accountApi';
  import { errorMessage } from '../lib/api';
  import { describe, isWarning } from '../lib/audit';
  import Button from '../lib/components/Button.svelte';
  import EmptyState from '../lib/components/EmptyState.svelte';
  import { formatDateTime } from '../lib/format';

  // The audit log, newest first: my own entries in Settings, everybody's
  // (with a "who" column) in Admin.
  let { all }: { all: boolean } = $props();

  let entries = $state<AuditEntry[] | null>(null); // null while the first page loads
  let more = $state(false);
  let busy = $state(false);
  let error = $state('');

  async function load() {
    if (busy) return;
    busy = true;
    try {
      const last = entries?.at(-1);
      const page = await listAudit(all, last?.id ?? 0);
      entries = [...(entries ?? []), ...page.entries];
      more = page.more;
      error = '';
    } catch (e) {
      entries = entries ?? [];
      error = errorMessage(e);
    } finally {
      busy = false;
    }
  }
  load();

  function who(e: AuditEntry): string {
    if (e.username) return e.username;
    return e.userId === null ? '—' : 'deleted user';
  }
</script>

<section class="panel">
  {#if entries === null}
    <div aria-busy="true" aria-label="Loading">
      {#each [0, 1, 2] as i (i)}
        <div class="row"><span class="bone"></span></div>
      {/each}
    </div>
  {:else if entries.length === 0}
    <EmptyState title={error ? 'The activity could not be loaded' : 'Nothing here yet'} text={error}>
      {#snippet icon()}{#if error}<AlertIcon size={22} />{:else}<HistoryIcon size={22} />{/if}{/snippet}
    </EmptyState>
  {:else}
    <ul>
      {#each entries as e (e.id)}
        <li class="row" class:warn={isWarning(e)}>
          <span class="when tabular">{formatDateTime(e.time * 1000)}</span>
          {#if all}<span class="who" title={who(e)}>{who(e)}</span>{/if}
          <span class="what">{describe(e)}</span>
          <span class="ip tabular">{e.ip || 'server console'}</span>
        </li>
      {/each}
    </ul>
    {#if more || error}
      <div class="foot">
        {#if error}<span class="error" role="alert">{error}</span>{/if}
        <Button loading={busy} onclick={load}>Show older</Button>
      </div>
    {/if}
  {/if}
</section>

<style>
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .row {
    display: flex;
    align-items: baseline;
    gap: var(--space-4);
    padding: var(--space-2) var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  .row:last-child {
    border-bottom: 0;
  }
  .when,
  .ip {
    flex: none;
    color: var(--muted);
    font-size: 12px;
    white-space: nowrap;
  }
  .when {
    width: 150px;
  }
  .who {
    flex: none;
    width: 110px;
    overflow: hidden;
    font-weight: 550;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .what {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .warn .what {
    color: var(--warning);
  }
  .foot {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-3);
    padding: var(--space-3);
    border-top: 1px solid var(--border);
  }
  .error {
    color: var(--danger);
  }
  .bone {
    width: 46%;
    height: 12px;
    margin: var(--space-1) 0;
    border-radius: var(--radius-s);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }
  @media (max-width: 767px) {
    .row {
      flex-wrap: wrap;
      gap: 0 var(--space-3);
    }
    .when {
      width: auto;
    }
    .who {
      width: auto;
    }
    .what {
      flex-basis: 100%;
      order: 3;
    }
    .ip {
      margin-left: auto;
    }
  }
</style>
