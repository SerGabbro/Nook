<script lang="ts">
  import ArrowRightIcon from '@lucide/svelte/icons/arrow-right';
  import BoxesIcon from '@lucide/svelte/icons/boxes';
  import CheckIcon from '@lucide/svelte/icons/circle-check';
  import HardDriveIcon from '@lucide/svelte/icons/hard-drive';
  import LaptopIcon from '@lucide/svelte/icons/laptop';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import UsersIcon from '@lucide/svelte/icons/users';
  import { listAudit, type AuditEntry } from '../../lib/accountApi';
  import { getSystem, listSpaces, listUsers, type AdminUser, type Space, type SystemInfo } from '../../lib/adminApi';
  import { errorMessage } from '../../lib/api';
  import { describe, isWarning } from '../../lib/audit';
  import { APP_NAME } from '../../lib/brand';
  import ProgressBar from '../../lib/components/ProgressBar.svelte';
  import { formatBytes, formatDateTime, formatDuration, plural } from '../../lib/format';

  // Admin › Overview: the numbers an administrator checks first, and a
  // short list of what needs doing. Everything links to its own section.

  let users = $state<AdminUser[] | null>(null);
  let spaces = $state<Space[]>([]);
  let sys = $state<SystemInfo | null>(null);
  let recent = $state<AuditEntry[]>([]);
  let loadError = $state('');

  async function load() {
    try {
      const [u, s, y, a] = await Promise.all([listUsers(), listSpaces(), getSystem(), listAudit(true)]);
      users = u.users;
      spaces = s.spaces;
      sys = y;
      recent = a.entries.slice(0, 8);
      loadError = '';
    } catch (e) {
      users = users ?? [];
      loadError = errorMessage(e);
    }
  }
  load();

  const stored = (x: { used: number; trashUsed: number }) => x.used + x.trashUsed;
  const admins = $derived((users ?? []).filter((u) => u.isAdmin).length);
  const disabled = $derived((users ?? []).filter((u) => u.disabled).length);
  const devices = $derived((users ?? []).reduce((n, u) => n + u.devices, 0));
  const inUsers = $derived((users ?? []).reduce((n, u) => n + stored(u), 0));
  const inSpaces = $derived(spaces.reduce((n, s) => n + stored(s), 0));
  const diskUsed = $derived(sys ? sys.diskTotal - sys.diskFree : 0);
  const diskPct = $derived(sys && sys.diskTotal > 0 ? Math.round((diskUsed / sys.diskTotal) * 100) : 0);
  const top = $derived([...(users ?? [])].sort((a, b) => stored(b) - stored(a)).slice(0, 5));
  const topMax = $derived(Math.max(1, ...top.map(stored)));

  type Todo = { text: string; href: string; tone: 'warn' | 'info' };
  const todos = $derived.by(() => {
    const out: Todo[] = [];
    if (sys?.diskAlmostFull) out.push({ text: `The disk is ${diskPct}% full. Uploads will start failing soon.`, href: '/admin/system', tone: 'warn' });
    if (sys?.rescan.error) out.push({ text: `The last storage rescan failed: ${sys.rescan.error}`, href: '/admin/system', tone: 'warn' });
    for (const u of users ?? []) {
      if (u.quota !== null && u.quota > 0 && stored(u) / u.quota >= 0.9)
        out.push({ text: `${u.username} has used ${Math.round((stored(u) / u.quota) * 100)}% of their storage limit.`, href: '/admin/users', tone: 'warn' });
    }
    const pending = (users ?? []).filter((u) => u.mustChangePassword && !u.disabled);
    if (pending.length > 0)
      out.push({
        text: `${pending.map((u) => u.username).join(', ')} still ${pending.length === 1 ? 'has' : 'have'} a temporary password.`,
        href: '/admin/users',
        tone: 'info',
      });
    const orphan = spaces.filter((s) => s.members.length === 0);
    if (orphan.length > 0) out.push({ text: `${plural(orphan.length, 'shared space')} without members: nobody can open ${orphan.length === 1 ? 'it' : 'them'}.`, href: '/admin/spaces', tone: 'info' });
    const unmanaged = spaces.filter((s) => s.members.length > 0 && !s.members.some((m) => m.canManage));
    if (unmanaged.length > 0)
      out.push({ text: `${plural(unmanaged.length, 'shared space')} without a manager: only administrators can change ${unmanaged.length === 1 ? 'it' : 'them'}.`, href: '/admin/spaces', tone: 'info' });
    return out;
  });
</script>

{#if loadError}
  <p class="error" role="alert">{loadError}</p>
{/if}

<div class="stats">
  <a class="stat" href="/admin/users">
    <span class="stat-icon"><UsersIcon size={17} /></span>
    <span class="stat-label">Users</span>
    <span class="stat-value tabular">{users ? users.length : '–'}</span>
    <span class="stat-note">{plural(admins, 'administrator')}{disabled ? ` · ${disabled} disabled` : ''}</span>
  </a>
  <a class="stat" href="/admin/spaces">
    <span class="stat-icon"><BoxesIcon size={17} /></span>
    <span class="stat-label">Shared spaces</span>
    <span class="stat-value tabular">{users ? spaces.length : '–'}</span>
    <span class="stat-note tabular">{formatBytes(inSpaces)} stored</span>
  </a>
  <a class="stat" href="/admin/users">
    <span class="stat-icon"><LaptopIcon size={17} /></span>
    <span class="stat-label">Sync devices</span>
    <span class="stat-value tabular">{users ? devices : '–'}</span>
    <span class="stat-note tabular">{formatBytes(inUsers)} in personal files</span>
  </a>
  <a class="stat" href="/admin/system">
    <span class="stat-icon" class:warn={sys?.diskAlmostFull}><HardDriveIcon size={17} /></span>
    <span class="stat-label">Disk</span>
    <span class="stat-value tabular">{sys ? `${diskPct}%` : '–'}</span>
    {#if sys}
      <ProgressBar value={diskUsed} max={sys.diskTotal} label="Disk space used" />
      <span class="stat-note tabular">{formatBytes(sys.diskFree)} free of {formatBytes(sys.diskTotal)}</span>
    {/if}
  </a>
</div>

<div class="grid">
  <section class="card">
    <header class="card-head">
      <h2>Needs attention</h2>
    </header>
    {#if users === null}
      <div class="bone"></div>
    {:else if todos.length === 0}
      <p class="calm"><CheckIcon size={16} />Nothing to do. Everything looks fine.</p>
    {:else}
      <ul class="todos">
        {#each todos as t, i (i)}
          <li class={t.tone}>
            <AlertIcon size={15} />
            <a href={t.href}>{t.text}</a>
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <section class="card">
    <header class="card-head">
      <h2>Server</h2>
      <a class="more" href="/admin/system">System <ArrowRightIcon size={13} /></a>
    </header>
    {#if sys}
      <dl>
        <dt>Version</dt>
        <dd>{APP_NAME} {sys.version}</dd>
        <dt>Running for</dt>
        <dd>{formatDuration(sys.uptimeSeconds)}</dd>
        <dt>Memory</dt>
        <dd class="tabular">{formatBytes(sys.memoryBytes)}</dd>
        <dt>Accounts</dt>
        <dd>Create them under Users, or on the server with <code>nookd admin create</code>.</dd>
      </dl>
    {:else}
      <div class="bone"></div>
    {/if}
  </section>

  <section class="card">
    <header class="card-head">
      <h2>Storage by user</h2>
      <a class="more" href="/admin/users">Users <ArrowRightIcon size={13} /></a>
    </header>
    {#if users === null}
      <div class="bone"></div>
    {:else}
      <ul class="usage">
        {#each top as u (u.id)}
          <li>
            <span class="who">{u.username}</span>
            <span class="amount tabular">{formatBytes(stored(u))}{u.quota !== null ? ` / ${formatBytes(u.quota)}` : ''}</span>
            <ProgressBar value={stored(u)} max={u.quota ?? topMax} limit={u.quota !== null} label="Storage used by {u.username}" />
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <section class="card">
    <header class="card-head">
      <h2>Recent activity</h2>
      <a class="more" href="/admin/activity">All activity <ArrowRightIcon size={13} /></a>
    </header>
    {#if recent.length === 0}
      <p class="calm">{users === null ? '' : 'Nothing recorded yet.'}</p>
    {:else}
      <ul class="feed">
        {#each recent as e (e.id)}
          <li class:warn={isWarning(e)}>
            <span class="feed-who">{e.username || 'someone'}</span>
            <span class="feed-what">{describe(e)}</span>
            <span class="feed-when tabular">{formatDateTime(e.time * 1000)}</span>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</div>

<style>
  .stats {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: var(--space-3);
  }
  .stat {
    display: grid;
    align-content: start;
    gap: 6px;
    padding: var(--space-4);
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    color: inherit;
    text-decoration: none;
    transition:
      border-color var(--transition),
      transform var(--transition);
  }
  .stat:hover {
    border-color: var(--border-strong);
  }
  .stat-icon {
    display: grid;
    place-items: center;
    width: 32px;
    height: 32px;
    margin-bottom: var(--space-1);
    border-radius: var(--radius);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .stat-icon.warn {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }
  .stat-label {
    color: var(--muted);
    font-size: 13px;
    font-weight: 550;
  }
  .stat-value {
    font-size: 28px;
    font-weight: 680;
    letter-spacing: -0.03em;
    line-height: 1.1;
  }
  .stat-note {
    color: var(--muted);
    font-size: 12px;
  }

  .grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space-3);
  }
  .card {
    display: grid;
    align-content: start;
    gap: var(--space-3);
    min-width: 0;
    padding: var(--space-4) var(--space-5) var(--space-5);
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
  }
  .card-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
  }
  h2 {
    margin: 0;
    font-size: 14px;
    font-weight: 650;
  }
  .more {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    color: var(--muted);
    font-size: 13px;
    text-decoration: none;
  }
  .more:hover {
    color: var(--accent);
  }
  ul {
    display: grid;
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .calm {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    margin: 0;
    color: var(--muted);
  }
  .calm :global(svg) {
    color: var(--success);
  }
  .todos {
    gap: var(--space-2);
  }
  .todos li {
    display: flex;
    align-items: flex-start;
    gap: var(--space-2);
    padding: var(--space-2) var(--space-3);
    border-radius: var(--radius);
    background: var(--surface-2);
  }
  .todos li :global(svg) {
    flex: none;
    margin-top: 3px;
    color: var(--muted);
  }
  .todos li.warn {
    background: color-mix(in srgb, var(--warning) 10%, transparent);
  }
  .todos li.warn :global(svg) {
    color: var(--warning);
  }
  .todos a {
    color: var(--text);
    text-decoration: none;
  }
  .todos a:hover {
    text-decoration: underline;
  }
  dl {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--space-2) var(--space-4);
    margin: 0;
  }
  dt {
    color: var(--muted);
  }
  dd {
    margin: 0;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 12px;
  }
  .usage {
    gap: var(--space-3);
  }
  .usage li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 6px var(--space-3);
  }
  .usage li :global(progress) {
    grid-column: 1 / -1;
  }
  .who {
    overflow: hidden;
    font-weight: 550;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .amount {
    color: var(--muted);
    font-size: 13px;
  }
  .feed li {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--space-3);
    padding: var(--space-2) 0;
    border-bottom: 1px solid var(--border);
    font-size: 13px;
  }
  .feed li:last-child {
    border-bottom: 0;
  }
  .feed-who {
    font-weight: 600;
  }
  .feed-what {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .feed li.warn .feed-what {
    color: var(--warning);
  }
  .feed-when {
    color: var(--muted);
    white-space: nowrap;
  }
  .error {
    margin: 0;
    color: var(--danger);
  }
  .bone {
    height: 72px;
    border-radius: var(--radius);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }
  @media (max-width: 1100px) {
    .stats {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 560px) {
    .feed li {
      grid-template-columns: minmax(0, 1fr);
      gap: 0;
    }
  }
</style>
