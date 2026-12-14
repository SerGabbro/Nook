<script lang="ts">
  import KeyIcon from '@lucide/svelte/icons/key-round';
  import PencilIcon from '@lucide/svelte/icons/pencil';
  import PlusIcon from '@lucide/svelte/icons/plus';
  import TrashIcon from '@lucide/svelte/icons/trash-2';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import { createUser, deleteUser, listUsers, resetPassword, updateUser, type AdminUser } from '../../lib/adminApi';
  import { errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import CopyField from '../../lib/components/CopyField.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import Input from '../../lib/components/Input.svelte';
  import Select from '../../lib/components/Select.svelte';
  import ProgressBar from '../../lib/components/ProgressBar.svelte';
  import SearchIcon from '@lucide/svelte/icons/search';
  import { formatBytes, formatDate, plural } from '../../lib/format';
  import { session } from '../../lib/session.svelte';
  import { toast } from '../../lib/toast.svelte';
  import { refreshVolumes } from '../../lib/volumes.svelte';

  // Admin › Users: who has an account, how much they store, and the four
  // things an administrator can do to an account.

  let users = $state<AdminUser[] | null>(null); // null while the first load is running
  let holdDays = $state(30);
  let loadError = $state('');

  async function load() {
    try {
      const u = await listUsers();
      users = u.users;
      holdDays = u.holdDays;
      loadError = '';
    } catch (e) {
      users = users ?? [];
      loadError = errorMessage(e);
    }
  }
  load();

  const isMe = (u: AdminUser) => u.id === session.user?.id;

  let filter = $state('');
  const shown = $derived((users ?? []).filter((u) => u.username.includes(filter.trim().toLowerCase())));

  function usageText(u: AdminUser): string {
    const used = formatBytes(u.used + u.trashUsed);
    return u.quota === null ? `${used} used` : `${used} of ${formatBytes(u.quota)}`;
  }

  // ── Create / edit ──────────────────────────────────────────────────────
  const GB = 1024 ** 3;
  const ROLES = [
    { value: 'member', label: 'Member' },
    { value: 'admin', label: 'Administrator' },
  ];
  const STATES = [
    { value: 'active', label: 'Active' },
    { value: 'disabled', label: 'Disabled: cannot sign in' },
  ];

  type Draft = {
    /** The account being edited; null when creating one. */
    original: AdminUser | null;
    username: string;
    role: string;
    state: string;
    /** Storage limit in GB as typed; empty = no limit. */
    quota: string;
    quotaAsLoaded: string;
    error: string;
    busy: boolean;
  };
  let draft = $state<Draft | null>(null);

  function edit(u: AdminUser | null) {
    const quota = u?.quota ? String(+(u.quota / GB).toFixed(2)) : '';
    draft = {
      original: u,
      username: u?.username ?? '',
      role: u?.isAdmin ? 'admin' : 'member',
      state: u?.disabled ? 'disabled' : 'active',
      quota,
      quotaAsLoaded: quota,
      error: '',
      busy: false,
    };
  }

  /** The typed limit in bytes, null for "no limit", or undefined if it is not a number. */
  function parseQuota(d: Draft): number | null | undefined {
    const text = d.quota.trim().replace(',', '.');
    if (text === d.quotaAsLoaded) return d.original?.quota ?? null; // untouched: keep the exact value
    if (text === '') return null;
    const n = Number(text);
    return Number.isFinite(n) && n > 0 ? Math.round(n * GB) : undefined;
  }

  /** A temporary password to hand over: shown once, in its own dialog. */
  let handover = $state<{ username: string; password: string; isNew: boolean } | null>(null);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    const d = draft;
    if (!d || d.busy) return;
    const quota = parseQuota(d);
    if (quota === undefined) {
      d.error = 'The storage limit must be a number of GB, or empty for no limit.';
      return;
    }
    d.busy = true;
    d.error = '';
    try {
      if (d.original) {
        await updateUser(d.original.id, d.role === 'admin', d.state === 'disabled', quota);
        toast('Changes saved.');
      } else {
        const made = await createUser(d.username, d.role === 'admin', quota);
        handover = { username: made.user.username, password: made.temporaryPassword, isNew: true };
      }
      draft = null;
    } catch (err) {
      d.error = errorMessage(err);
      d.busy = false;
    }
    await load();
    if (d.original && isMe(d.original)) refreshVolumes(); // my own storage limit may have changed
  }

  // ── Reset password ─────────────────────────────────────────────────────
  let resetting = $state<{ user: AdminUser; error: string; busy: boolean } | null>(null);

  async function confirmReset() {
    const r = resetting;
    if (!r || r.busy) return;
    r.busy = true;
    try {
      const out = await resetPassword(r.user.id);
      resetting = null;
      handover = { username: r.user.username, password: out.temporaryPassword, isNew: false };
    } catch (err) {
      r.error = errorMessage(err);
      r.busy = false;
    }
    await load();
  }

  // ── Delete ─────────────────────────────────────────────────────────────
  let deleting = $state<{ user: AdminUser; typed: string; error: string; busy: boolean } | null>(null);

  async function confirmDelete(e: SubmitEvent) {
    e.preventDefault();
    const d = deleting;
    if (!d || d.busy || d.typed.trim().toLowerCase() !== d.user.username) return;
    d.busy = true;
    try {
      await deleteUser(d.user.id, d.typed.trim());
      deleting = null;
      toast(`Deleted ${d.user.username}.`);
    } catch (err) {
      d.error = errorMessage(err);
      d.busy = false;
    }
    await load();
  }
</script>

<div class="head">
  <label class="filter">
    <SearchIcon size={15} />
    <input type="search" placeholder="Filter users" aria-label="Filter users" bind:value={filter} />
  </label>
  <span class="count tabular">{users ? plural(users.length, 'account') : ''}</span>
  <Button variant="primary" onclick={() => edit(null)}><PlusIcon size={15} />New user</Button>
</div>

<section class="panel">
  {#if users === null}
    <div aria-busy="true" aria-label="Loading">
      {#each [0, 1] as i (i)}
        <div class="row"><span class="bone tile"></span><span class="bone line"></span></div>
      {/each}
    </div>
  {:else if loadError}
    <EmptyState title="The users could not be loaded" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  {:else if shown.length === 0}
    <EmptyState title="No user matches" text="Nobody’s name contains “{filter.trim()}”." />
  {:else}
    <table>
      <thead>
        <tr>
          <th class="c-user">User</th>
          <th class="c-role">Role</th>
          <th class="c-storage">Storage</th>
          <th class="c-dev">Devices</th>
          <th class="c-since">Since</th>
          <th class="c-acts"><span class="offscreen">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each shown as u (u.id)}
          <tr class:off={u.disabled}>
            <td class="c-user">
              <div class="user">
                <span class="avatar" aria-hidden="true">{u.username.charAt(0).toUpperCase()}</span>
                <span class="name">
                  <span class="uname">{u.username}</span>
                  {#if isMe(u)}<span class="badge">You</span>{/if}
                  {#if u.disabled}<span class="badge danger">Disabled</span>{/if}
                  {#if u.mustChangePassword && !u.disabled}<span class="badge warn">Temporary password</span>{/if}
                </span>
              </div>
            </td>
            <td class="c-role">{#if u.isAdmin}<span class="badge accent">Administrator</span>{:else}<span class="muted">Member</span>{/if}</td>
            <td class="c-storage">
              <div class="storage">
                <span class="tabular">{usageText(u)}</span>
                {#if u.quota !== null}<ProgressBar value={u.used + u.trashUsed} max={u.quota} label="Storage used by {u.username}" />{/if}
              </div>
            </td>
            <td class="c-dev tabular">{u.devices}</td>
            <td class="c-since tabular">{formatDate(u.createdAt * 1000)}</td>
            <td class="c-acts">
              <span class="acts">
                <button type="button" class="row-action" aria-label="Edit {u.username}" title="Edit" onclick={() => edit(u)}><PencilIcon size={15} /></button>
                {#if !isMe(u)}
                  <button
                    type="button"
                    class="row-action"
                    aria-label="Reset the password of {u.username}"
                    title="Reset password"
                    onclick={() => (resetting = { user: u, error: '', busy: false })}
                  >
                    <KeyIcon size={15} />
                  </button>
                  <button
                    type="button"
                    class="row-action danger"
                    aria-label="Delete {u.username}"
                    title="Delete"
                    onclick={() => (deleting = { user: u, typed: '', error: '', busy: false })}
                  >
                    <TrashIcon size={15} />
                  </button>
                {/if}
              </span>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>
<p class="foot-note">Accounts can also be created on the server with <code>nookd admin create</code>.</p>

{#if draft}
  {@const d = draft}
  {@const mine = !!d.original && isMe(d.original)}
  <Dialog title={d.original ? `Edit ${d.original.username}` : 'New user'} onclose={() => (draft = null)}>
    <form id="user-form" onsubmit={save}>
      {#if !d.original}
        <Input
          label="Username"
          name="new-username"
          bind:value={d.username}
          required
          autofocus
          autocomplete="off"
          hint="Lowercase letters, digits, dot, dash or underscore. It cannot be changed later."
        />
      {/if}
      {#if !mine}
        <div class="field">
          <span class="label">Role</span>
          <Select label="Role" bind:value={d.role} options={ROLES} />
          <p class="note">Administrators manage users and shared spaces. They still cannot open other people’s files.</p>
        </div>
      {/if}
      {#if d.original && !mine}
        <div class="field">
          <span class="label">Account</span>
          <Select label="Account state" bind:value={d.state} options={STATES} />
          {#if d.state === 'disabled' && !d.original.disabled}
            <p class="note">They are signed out at once and their devices stop syncing. Their files are kept.</p>
          {/if}
        </div>
      {/if}
      <Input label="Storage limit (GB)" name="user-quota" bind:value={d.quota} hint="Leave empty for no limit. Files in the trash count." />
      {#if mine}
        <p class="note">Your own role and account state can only be changed by another administrator.</p>
      {:else if d.original && (d.role === 'admin') !== d.original.isAdmin}
        <p class="note">Changing the role signs {d.original.username} out; they sign in again with the new role.</p>
      {/if}
      {#if !d.original}
        <p class="note">You will get a temporary password to give them. They choose their own the first time they sign in.</p>
      {/if}
      {#if d.error}<p class="error" role="alert">{d.error}</p>{/if}
    </form>
    {#snippet actions()}
      <Button onclick={() => (draft = null)}>Cancel</Button>
      <Button variant="primary" loading={d.busy} onclick={() => (document.getElementById('user-form') as HTMLFormElement).requestSubmit()}>
        {d.original ? 'Save' : 'Create user'}
      </Button>
    {/snippet}
  </Dialog>
{/if}

{#if resetting}
  {@const r = resetting}
  <Dialog size="s" title="Reset the password of {r.user.username}?" onclose={() => (resetting = null)}>
    <p class="dialog-text">
      Their current password stops working and they are signed out in every browser. You get a temporary password to give them; they are told
      about the reset when they next sign in. Their sync devices stay connected.
    </p>
    {#if r.error}<p class="error" role="alert">{r.error}</p>{/if}
    {#snippet actions()}
      <Button onclick={() => (resetting = null)}>Cancel</Button>
      <Button variant="primary" loading={r.busy} onclick={confirmReset}>Reset password</Button>
    {/snippet}
  </Dialog>
{/if}

{#if handover}
  {@const h = handover}
  <Dialog title={h.isNew ? `${h.username} was created` : `New password for ${h.username}`} onclose={() => (handover = null)}>
    <p class="dialog-text">
      Give {h.username} this temporary password. It is shown only now: once you close this, nobody can see it again, and a lost one means
      another reset.
    </p>
    <CopyField label="Temporary password" value={h.password} />
    <p class="note">They sign in as <strong>{h.username}</strong> and are asked to choose their own password straight away.</p>
    {#snippet actions()}
      <Button variant="primary" onclick={() => (handover = null)}>Done</Button>
    {/snippet}
  </Dialog>
{/if}

{#if deleting}
  {@const d = deleting}
  <Dialog title="Delete {d.user.username}?" onclose={() => (deleting = null)}>
    <form id="delete-user-form" onsubmit={confirmDelete}>
      <p class="dialog-text">
        The account, its sessions, {d.user.devices === 0 ? 'devices' : plural(d.user.devices, 'connected device')} and transfer links go at once, and
        <span class="tabular">{formatBytes(d.user.used + d.user.trashUsed)}</span> of files disappear from Nook. Files they put in shared spaces
        stay there. Their own files stay on the server’s disk for {holdDays} days, where only someone with access to the server can recover
        them, and are then erased.
      </p>
      <p class="note">To keep the files and only stop access, disable the account instead.</p>
      <Input label="Type the username to confirm" name="confirm-username" bind:value={d.typed} error={d.error} autofocus autocomplete="off" />
    </form>
    {#snippet actions()}
      <Button onclick={() => (deleting = null)}>Cancel</Button>
      <Button
        variant="danger"
        loading={d.busy}
        disabled={d.typed.trim().toLowerCase() !== d.user.username}
        onclick={() => (document.getElementById('delete-user-form') as HTMLFormElement).requestSubmit()}
      >
        Delete user
      </Button>
    {/snippet}
  </Dialog>
{/if}

<style>
  .head {
    display: flex;
    align-items: center;
    gap: var(--space-3);
  }
  .filter {
    display: flex;
    flex: 1;
    align-items: center;
    gap: var(--space-2);
    min-width: 0;
    max-width: 320px;
    height: 36px;
    padding: 0 var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--muted);
  }
  .filter:focus-within {
    border-color: var(--accent);
    box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 18%, transparent);
  }
  .filter input {
    flex: 1;
    width: 0;
    min-width: 0;
    border: 0;
    outline: 0;
    background: none;
  }
  .count {
    margin-left: auto;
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
    height: 60px;
    padding: var(--space-2) var(--space-3);
    border-bottom: 1px solid var(--border);
    vertical-align: middle;
  }
  tbody tr:last-child td {
    border-bottom: 0;
  }
  tbody tr:hover {
    background: color-mix(in srgb, var(--surface-2) 60%, transparent);
  }
  .c-user {
    padding-left: var(--space-4);
  }
  .c-storage {
    width: 24%;
  }
  .c-dev {
    width: 80px;
    text-align: right;
  }
  th.c-dev {
    text-align: right;
  }
  .c-since {
    width: 120px;
    color: var(--muted);
    white-space: nowrap;
  }
  .c-acts {
    width: 1%;
    padding-right: var(--space-3);
  }
  .user {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-width: 0;
  }
  .uname {
    font-weight: 600;
  }
  .muted {
    color: var(--muted);
  }
  .storage {
    display: grid;
    gap: 6px;
    font-size: 13px;
  }
  .off td {
    color: var(--muted);
  }
  .foot-note {
    margin: 0;
    color: var(--muted);
    font-size: 12px;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 12px;
  }
  .row {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 56px;
    padding: var(--space-2) var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  .row:last-child {
    border-bottom: 0;
  }
  .avatar {
    display: grid;
    flex: none;
    place-items: center;
    width: 30px;
    height: 30px;
    border-radius: 50%;
    background: var(--accent-soft);
    color: var(--accent);
    font-weight: 650;
  }
  .off .avatar {
    background: var(--surface-2);
    color: var(--muted);
  }
  .name {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-1) var(--space-2);
    font-weight: 550;
  }
  .badge {
    padding: 0 var(--space-2);
    border-radius: 999px;
    background: var(--surface-2);
    color: var(--muted);
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
    white-space: nowrap;
  }
  .badge.accent {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .badge.danger {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }
  .badge.warn {
    background: color-mix(in srgb, var(--warning) 14%, transparent);
    /* Pulled toward the text colour: plain --warning on its own tint is 4.1:1. */
    color: color-mix(in srgb, var(--warning) 80%, var(--text));
  }
  .acts {
    display: flex;
    flex: none;
    gap: var(--space-1);
  }
  .row-action {
    display: inline-grid;
    flex: none;
    place-items: center;
    width: 30px;
    height: 30px;
    padding: 0;
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  .row-action:hover {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .row-action.danger:hover {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }

  form {
    display: grid;
    gap: var(--space-4);
  }
  .field {
    display: grid;
    justify-items: start;
    gap: var(--space-1);
  }
  .label {
    font-weight: 550;
  }
  .note,
  .dialog-text {
    margin: 0;
    color: var(--muted);
  }
  .note {
    font-size: 12px;
  }
  .error {
    margin: 0;
    color: var(--danger);
  }

  .bone {
    border-radius: var(--radius-s);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  .bone.tile {
    width: 30px;
    height: 30px;
    border-radius: 50%;
  }
  .bone.line {
    width: 34%;
    height: 12px;
  }
  @keyframes pulse {
    50% {
      opacity: 0.45;
    }
  }
  @media (max-width: 900px) {
    .c-since,
    .c-dev,
    .c-role {
      display: none;
    }
  }
  @media (max-width: 600px) {
    .c-storage {
      display: none;
    }
    .count {
      display: none;
    }
  }
</style>
