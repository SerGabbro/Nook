<script lang="ts">
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { getSystem, startRescan, type SystemInfo } from '../../lib/adminApi';
  import { errorMessage } from '../../lib/api';
  import { APP_NAME } from '../../lib/brand';
  import Button from '../../lib/components/Button.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import ProgressBar from '../../lib/components/ProgressBar.svelte';
  import { formatBytes, formatDateTime, formatDuration } from '../../lib/format';
  import { refreshStatus } from '../../lib/status.svelte';
  import { toast } from '../../lib/toast.svelte';

  // Admin › System: is the disk filling up, is the server healthy, and the
  // one maintenance action there is.

  let sys = $state<SystemInfo | null>(null);
  let loadError = $state('');

  async function load() {
    try {
      sys = await getSystem();
      loadError = '';
    } catch (e) {
      loadError = errorMessage(e);
    }
  }
  load();

  // Follow a running rescan closely; otherwise a glance every half minute is enough.
  $effect(() => {
    const timer = setInterval(load, sys?.rescan.running ? 2000 : 30000);
    return () => clearInterval(timer);
  });

  const used = $derived(sys ? sys.diskTotal - sys.diskFree : 0);
  const percent = $derived(sys && sys.diskTotal > 0 ? Math.round((used / sys.diskTotal) * 100) : 0);

  let starting = $state(false);
  async function rescan() {
    starting = true;
    try {
      await startRescan();
      await load();
    } catch (e) {
      toast(errorMessage(e), 'error');
    } finally {
      starting = false;
    }
  }

  // The banner across the app follows the same number; keep it in step.
  $effect(() => {
    if (sys) refreshStatus();
  });
</script>

{#if !sys}
  <section class="card">
    {#if loadError}
      <EmptyState title="The system information could not be loaded" text={loadError}>
        {#snippet icon()}<AlertIcon size={22} />{/snippet}
      </EmptyState>
    {:else}
      <div class="bone" aria-busy="true" aria-label="Loading"></div>
    {/if}
  </section>
{:else}
  {@const s = sys}
  <div class="grid">
    <section class="card">
      <h2>Disk</h2>
      <p class="big tabular">{formatBytes(s.diskFree)} <span>free of {formatBytes(s.diskTotal)}</span></p>
      <ProgressBar value={used} max={s.diskTotal} label="Disk space used" />
      <p class="note tabular" class:warn={s.diskAlmostFull}>
        {percent}% used.
        {#if s.diskAlmostFull}
          Above {s.diskWarnAt}%: everyone sees a warning, and uploads will start failing when it is full. Empty trashes, delete what is not
          needed, or move the data to a larger disk.
        {:else}
          Everyone is warned when it passes {s.diskWarnAt}%.
        {/if}
      </p>
    </section>

    <section class="card">
      <h2>Server</h2>
      <dl>
        <dt>Version</dt>
        <dd>{APP_NAME} {s.version}</dd>
        <dt>Running for</dt>
        <dd>{formatDuration(s.uptimeSeconds)}</dd>
        <dt>Memory in use</dt>
        <dd class="tabular">{formatBytes(s.memoryBytes)}</dd>
      </dl>
    </section>

    <section class="card wide">
      <h2>Rescan storage</h2>
      <p class="note">
        Compares the files on the disk with what {APP_NAME} knows about them and corrects the difference. It runs by itself every 6 hours; run
        it now after copying files onto the disk by hand, or restoring a backup. Large libraries take a few minutes, and folders are briefly
        busy while they are checked.
      </p>
      <div class="rescan">
        <Button loading={starting || s.rescan.running} onclick={rescan}>{s.rescan.running ? 'Rescanning…' : 'Rescan now'}</Button>
        <span class="note" class:warn={!!s.rescan.error} role="status">
          {#if s.rescan.running}
            Running. You can leave this page.
          {:else if s.rescan.error}
            {s.rescan.error}
          {:else if s.rescan.finishedAt}
            Last run from here finished {formatDateTime(s.rescan.finishedAt * 1000)}.
          {/if}
        </span>
      </div>
    </section>
  </div>
  {#if loadError}<p class="note warn" role="alert">Not refreshing: {loadError}</p>{/if}
{/if}

<style>
  .grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space-4);
  }
  .card {
    display: grid;
    align-content: start;
    gap: var(--space-3);
    padding: var(--space-5);
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
  }
  .wide {
    grid-column: 1 / -1;
  }
  h2 {
    margin: 0;
    font-size: 14px;
    font-weight: 650;
  }
  .big {
    margin: 0;
    font-size: 20px;
    font-weight: 650;
    letter-spacing: -0.01em;
  }
  .big span {
    color: var(--muted);
    font-size: 13px;
    font-weight: 400;
    letter-spacing: 0;
  }
  .note {
    max-width: 80ch;
    margin: 0;
    color: var(--muted);
  }
  .warn {
    color: var(--warning);
  }
  dl {
    display: grid;
    grid-template-columns: auto 1fr;
    gap: var(--space-2) var(--space-6);
    margin: 0;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
    font-weight: 550;
  }
  .rescan {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-3);
  }
  .bone {
    width: 40%;
    height: 14px;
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
    .grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
