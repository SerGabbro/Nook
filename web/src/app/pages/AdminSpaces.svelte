<script lang="ts">
  import PencilIcon from '@lucide/svelte/icons/pencil';
  import PlusIcon from '@lucide/svelte/icons/plus';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import UsersIcon from '@lucide/svelte/icons/users';
  import { listSpaces, listUsers, type AdminUser, type Space } from '../../lib/adminApi';
  import { errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import ProgressBar from '../../lib/components/ProgressBar.svelte';
  import { formatBytes, formatDate, plural } from '../../lib/format';
  import { refreshVolumes } from '../../lib/volumes.svelte';
  import SpaceDialog from '../SpaceDialog.svelte';

  // Admin › Shared spaces: every space, whoever made it, and who is in it.
  // Members make their own spaces too; administrators can step in on any.

  let spaces = $state<Space[] | null>(null); // null while the first load is running
  let users = $state<AdminUser[]>([]);
  let holdDays = $state(30);
  let loadError = $state('');

  async function load() {
    try {
      const [s, u] = await Promise.all([listSpaces(), listUsers()]);
      spaces = s.spaces;
      holdDays = s.holdDays;
      users = u.users;
      loadError = '';
    } catch (e) {
      spaces = spaces ?? [];
      loadError = errorMessage(e);
    }
  }
  load();

  function usageText(s: Space): string {
    const used = formatBytes(s.used + s.trashUsed);
    return s.quota === null ? used : `${used} of ${formatBytes(s.quota)}`;
  }
  const managers = (s: Space) => s.members.filter((m) => m.canManage);

  let editing = $state<{ space: Space | null } | null>(null);

  function changed() {
    load();
    refreshVolumes(); // my own membership may have changed
  }
</script>

<div class="head">
  <span class="count tabular">{spaces ? plural(spaces.length, 'space') : ''}</span>
  <Button variant="primary" onclick={() => (editing = { space: null })}><PlusIcon size={15} />New space</Button>
</div>

<section class="panel">
  {#if spaces === null}
    <div class="loading" aria-busy="true" aria-label="Loading">
      {#each [0, 1] as i (i)}
        <div class="bone"></div>
      {/each}
    </div>
  {:else if loadError}
    <EmptyState title="The spaces could not be loaded" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if spaces.length === 0}
    <EmptyState title="No shared spaces yet" text="Anyone can create one from the sidebar. You can also make one here and choose who manages it.">
      {#snippet icon()}<UsersIcon size={22} />{/snippet}
    </EmptyState>
  {:else}
    <table>
      <thead>
        <tr>
          <th class="c-name">Space</th>
          <th class="c-members">Members</th>
          <th class="c-storage">Storage</th>
          <th class="c-since">Created</th>
          <th class="c-acts"><span class="offscreen">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each spaces as s (s.id)}
          {@const mgr = managers(s)}
          <tr>
            <td class="c-name">
              <div class="space">
                <span class="dot" aria-hidden="true">{s.name.charAt(0).toUpperCase()}</span>
                <span class="text">
                  <span class="sname">{s.name}</span>
                  <span class="sub" class:warn={s.members.length > 0 && mgr.length === 0}>
                    {s.members.length === 0 ? 'No members' : mgr.length === 0 ? 'No manager' : `Managed by ${mgr.map((m) => m.username).join(', ')}`}
                  </span>
                </span>
              </div>
            </td>
            <td class="c-members">
              {#if s.members.length === 0}
                <span class="warn">Nobody can open it</span>
              {:else}
                <span class="stack" title={s.members.map((m) => `${m.username}${m.canManage ? ' (manager)' : m.canWrite ? '' : ' (view only)'}`).join('\n')}>
                  {#each s.members.slice(0, 5) as m (m.userId)}
                    <span class="avatar" class:mgr={m.canManage}>{m.username.charAt(0).toUpperCase()}</span>
                  {/each}
                  {#if s.members.length > 5}<span class="avatar more">+{s.members.length - 5}</span>{/if}
                </span>
              {/if}
            </td>
            <td class="c-storage">
              <div class="storage">
                <span class="tabular">{usageText(s)}</span>
                {#if s.quota !== null}<ProgressBar value={s.used + s.trashUsed} max={s.quota} label="Storage used by {s.name}" />{/if}
              </div>
            </td>
            <td class="c-since tabular">{formatDate(s.createdAt * 1000)}</td>
            <td class="c-acts">
              <button type="button" class="row-action" aria-label="Edit {s.name}" title="Edit, members, delete" onclick={() => (editing = { space: s })}>
                <PencilIcon size={15} />
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

{#if editing}
  <SpaceDialog scope="admin" space={editing.space} {users} {holdDays} onchanged={changed} onclose={() => (editing = null)} />
{/if}

<style>
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
  }
  .count {
    color: var(--muted);
    font-size: 13px;
  }
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  table {
    width: 100%;
    border-collapse: collapse;
  }
  th {
    height: 38px;
    padding: 0 var(--space-3);
    border-bottom: 1px solid var(--border);
    background: color-mix(in srgb, var(--surface-2) 50%, transparent);
    color: var(--muted);
    font-size: 12px;
    font-weight: 600;
    letter-spacing: 0.02em;
    text-align: left;
    text-transform: uppercase;
    white-space: nowrap;
  }
  td {
    height: 64px;
    padding: var(--space-2) var(--space-3);
    border-bottom: 1px solid var(--border);
  }
  tbody tr:last-child td {
    border-bottom: 0;
  }
  tbody tr:hover {
    background: color-mix(in srgb, var(--surface-2) 60%, transparent);
  }
  .c-name {
    padding-left: var(--space-4);
  }
  .c-storage {
    width: 24%;
  }
  .c-since {
    width: 120px;
    color: var(--muted);
    white-space: nowrap;
  }
  .c-acts {
    width: 1%;
  }
  .space {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }
  .dot {
    display: grid;
    flex: none;
    place-items: center;
    width: 32px;
    height: 32px;
    border-radius: var(--radius-s);
    background: var(--brand-gradient);
    color: #fff;
    font-weight: 700;
  }
  .text {
    display: grid;
    min-width: 0;
    line-height: 1.35;
  }
  .sname {
    overflow: hidden;
    font-weight: 600;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .sub {
    overflow: hidden;
    color: var(--muted);
    font-size: 12px;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .warn {
    color: var(--warning);
  }
  .stack {
    display: inline-flex;
    padding-left: 6px;
  }
  .avatar {
    display: grid;
    place-items: center;
    width: 26px;
    height: 26px;
    margin-left: -6px;
    border: 2px solid var(--surface);
    border-radius: 50%;
    background: var(--surface-2);
    color: var(--muted);
    font-size: 11px;
    font-weight: 650;
  }
  .avatar.mgr {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .avatar.more {
    width: auto;
    padding: 0 6px;
    border-radius: 13px;
  }
  .storage {
    display: grid;
    gap: 6px;
    font-size: 13px;
  }
  .row-action {
    display: inline-grid;
    place-items: center;
    width: 32px;
    height: 32px;
    padding: 0;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    cursor: pointer;
  }
  .row-action:hover {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .loading {
    display: grid;
    gap: var(--space-2);
    padding: var(--space-4);
  }
  .bone {
    height: 44px;
    border-radius: var(--radius);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }
  @media (max-width: 900px) {
    .c-since,
    .c-members {
      display: none;
    }
  }
  @media (max-width: 600px) {
    .c-storage {
      display: none;
    }
  }
</style>
