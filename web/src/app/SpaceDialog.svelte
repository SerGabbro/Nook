<script lang="ts">
  import LogOutIcon from '@lucide/svelte/icons/log-out';
  import TrashIcon from '@lucide/svelte/icons/trash-2';
  import XIcon from '@lucide/svelte/icons/x';
  import { errorMessage } from '../lib/api';
  import Button from '../lib/components/Button.svelte';
  import Dialog from '../lib/components/Dialog.svelte';
  import Input from '../lib/components/Input.svelte';
  import Select from '../lib/components/Select.svelte';
  import { formatBytes, plural } from '../lib/format';
  import { session } from '../lib/session.svelte';
  import {
    createSpace,
    deleteSpace,
    removeMember,
    roleOf,
    ROLES,
    setMember,
    updateSpace,
    type DirectoryUser,
    type Role,
    type Scope,
    type Space,
  } from '../lib/spacesApi';
  import { toast } from '../lib/toast.svelte';

  // One dialog for a shared space, wherever it is opened from:
  //  - the Admin page (scope "admin"): every space, with a storage limit;
  //  - the sidebar and the file browser (scope "member"): whoever creates a
  //    space manages it; its managers rename it, choose members and delete
  //    it; everyone else sees who is in it and can leave.
  let {
    scope,
    space,
    users,
    canManage = scope === 'admin',
    holdDays = 30,
    onchanged,
    onclose,
  }: {
    scope: Scope;
    /** null: create a new one. */
    space: Space | null;
    /** Who can be added. */
    users: DirectoryUser[];
    canManage?: boolean;
    holdDays?: number;
    /** After anything was saved: reload what shows spaces. `gone`: I no longer see it. */
    onchanged: (gone?: boolean) => void;
    onclose: () => void;
  } = $props();

  const me = $derived(session.user?.id ?? 0);
  const GB = 1024 ** 3;

  // svelte-ignore state_referenced_locally
  const quotaAsLoaded = space?.quota ? String(+(space.quota / GB).toFixed(2)) : '';
  // svelte-ignore state_referenced_locally
  let name = $state(space?.name ?? '');
  let quota = $state(quotaAsLoaded);
  // svelte-ignore state_referenced_locally
  let members = $state<{ userId: number; username: string; role: Role }[]>(
    (space?.members ?? []).map((m) => ({ userId: m.userId, username: m.username, role: roleOf(m) })),
  );
  let adding = $state('');
  let error = $state('');
  let busy = $state(false);
  /** A second step inside the dialog: confirm deleting or leaving. */
  let step = $state<'edit' | 'delete' | 'leave'>('edit');
  let typed = $state('');

  const editable = $derived(space === null || canManage);
  const creatingAsMember = $derived(space === null && scope === 'member');
  const candidates = $derived(users.filter((u) => u.id !== (creatingAsMember ? me : -1) && !members.some((m) => m.userId === u.id)));
  const managers = $derived(members.filter((m) => m.role === 'manage').length + (creatingAsMember ? 1 : 0));

  function addMember(id: string) {
    const user = users.find((u) => String(u.id) === id);
    if (!user) return;
    members.push({ userId: user.id, username: user.username, role: 'edit' });
    adding = '';
  }

  function parseQuota(): number | null | undefined {
    const text = quota.trim().replace(',', '.');
    if (text === quotaAsLoaded) return space?.quota ?? null; // untouched: keep the exact value
    if (text === '') return null;
    const n = Number(text);
    return Number.isFinite(n) && n > 0 ? Math.round(n * GB) : undefined;
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    const clean = name.trim();
    const q = scope === 'admin' ? parseQuota() : (space?.quota ?? null);
    if (!clean) {
      error = 'Give the space a name.';
      return;
    }
    if (q === undefined) {
      error = 'The storage limit must be a number of GB, or empty for no limit.';
      return;
    }
    if (scope === 'member' && managers === 0) {
      error = 'Someone has to manage the space: make at least one member a manager.';
      return;
    }
    busy = true;
    error = '';
    try {
      const o = space;
      if (!o) {
        await createSpace(scope, clean, q, members);
      } else {
        // Only what changed is sent, so the audit log says what was done.
        // New managers first, removals last: a space must never be left
        // without one along the way.
        if (clean !== o.name || (scope === 'admin' && q !== o.quota)) await updateSpace(scope, o.id, clean, q);
        const changed = members.filter((m) => {
          const was = o.members.find((x) => x.userId === m.userId);
          return !was || roleOf(was) !== m.role;
        });
        changed.sort((a, b) => Number(b.role === 'manage') - Number(a.role === 'manage'));
        for (const m of changed) await setMember(scope, o.id, m.userId, m.role);
        for (const m of o.members) {
          if (!members.some((x) => x.userId === m.userId)) await removeMember(scope, o.id, m.userId);
        }
      }
      toast(o ? 'Changes saved.' : `Created “${clean}”.`);
      onchanged();
      onclose();
    } catch (err) {
      error = errorMessage(err);
      busy = false;
      onchanged(); // part of it may have been saved
    }
  }

  async function confirmDelete(e: SubmitEvent) {
    e.preventDefault();
    if (!space || busy || typed.trim() !== space.name) return;
    busy = true;
    try {
      await deleteSpace(scope, space.id, typed.trim());
      toast(`Deleted “${space.name}”.`);
      onchanged(true);
      onclose();
    } catch (err) {
      error = errorMessage(err);
      busy = false;
    }
  }

  async function leave() {
    if (!space || busy) return;
    busy = true;
    try {
      await removeMember(scope, space.id, me);
      toast(`You left “${space.name}”.`);
      onchanged(true);
      onclose();
    } catch (err) {
      error = errorMessage(err);
      busy = false;
    }
  }

  const title = $derived(
    step === 'delete' && space
      ? `Delete “${space.name}”?`
      : step === 'leave' && space
        ? `Leave “${space.name}”?`
        : space
          ? editable
            ? `Edit “${space.name}”`
            : space.name
          : 'New shared space',
  );
</script>

<Dialog size={step === 'edit' ? 'l' : 'm'} {title} {onclose}>
  {#if step === 'delete' && space}
    <form id="space-delete-form" onsubmit={confirmDelete}>
      <p class="text">
        {space.members.length === 0 ? 'The space' : `Its ${plural(space.members.length, 'member')}`} will lose access at once and
        <span class="tabular">{formatBytes(space.used + space.trashUsed)}</span> of files will disappear from Nook. The files stay on the
        server’s disk for {holdDays} days, where only someone with access to the server can recover them, and are then erased.
      </p>
      <Input label="Type the name of the space to confirm" name="confirm-name" bind:value={typed} {error} autofocus />
    </form>
  {:else if step === 'leave' && space}
    <p class="text">
      It disappears from your sidebar and your devices stop syncing it. The files stay in the space for the others. To come back, ask a
      manager of the space to add you again.
    </p>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
  {:else}
    <form id="space-form" onsubmit={save}>
      {#if editable}
        <Input label="Name" name="space-name" bind:value={name} required autofocus={!space} />
        {#if scope === 'admin'}
          <Input label="Storage limit (GB)" name="space-quota" bind:value={quota} hint="Leave empty for no limit." />
        {/if}
      {:else if space}
        <p class="text tabular">{plural(space.members.length, 'member')} · {formatBytes(space.used + space.trashUsed)} used</p>
      {/if}

      <fieldset>
        <legend>Members</legend>
        {#if creatingAsMember}
          <div class="member">
            <span class="avatar" aria-hidden="true">{session.user?.username.charAt(0).toUpperCase()}</span>
            <span class="who">{session.user?.username} <span class="you">You</span></span>
            <span class="role">Manager</span>
          </div>
        {:else if members.length === 0}
          <p class="note">Nobody can open this space until you add someone.</p>
        {/if}
        {#each members as m, i (m.userId)}
          <div class="member">
            <span class="avatar" aria-hidden="true">{m.username.charAt(0).toUpperCase()}</span>
            <span class="who">{m.username}{#if m.userId === me}<span class="you">You</span>{/if}</span>
            {#if editable}
              <Select label="Role of {m.username}" bind:value={() => m.role, (v) => (m.role = v as Role)} options={ROLES} />
              {#if scope === 'admin' || m.userId !== me}
                <button type="button" class="row-action" aria-label="Remove {m.username}" title="Remove" onclick={() => members.splice(i, 1)}>
                  <XIcon size={15} />
                </button>
              {:else}
                <span class="row-action" aria-hidden="true"></span>
              {/if}
            {:else}
              <span class="role">{ROLES.find((r) => r.value === m.role)?.label}</span>
            {/if}
          </div>
        {/each}
        {#if editable && candidates.length > 0}
          <Select
            label="Add a member"
            bind:value={adding}
            options={[{ value: '', label: 'Add a member…' }, ...candidates.map((u) => ({ value: String(u.id), label: u.disabled ? `${u.username} (disabled)` : u.username }))]}
            onchange={addMember}
          />
        {/if}
        {#if editable}
          <p class="note">Managers can rename the space, choose its members and delete it. View-only members cannot sync it.</p>
        {/if}
        {#if scope === 'admin' && !members.some((m) => m.userId === me)}
          <p class="note">You are not a member: add yourself if you want to see the files.</p>
        {/if}
      </fieldset>
      {#if error}<p class="error" role="alert">{error}</p>{/if}
    </form>
  {/if}

  {#snippet actions()}
    {#if step === 'delete' && space}
      <Button onclick={() => ((step = 'edit'), (error = ''))}>Back</Button>
      <Button
        variant="danger"
        loading={busy}
        disabled={typed.trim() !== space.name}
        onclick={() => (document.getElementById('space-delete-form') as HTMLFormElement).requestSubmit()}
      >
        Delete space
      </Button>
    {:else if step === 'leave'}
      <Button onclick={() => ((step = 'edit'), (error = ''))}>Back</Button>
      <Button variant="danger" loading={busy} onclick={leave}>Leave space</Button>
    {:else}
      {#if space}
        <span class="left">
          {#if canManage}
            <Button variant="ghost" onclick={() => ((step = 'delete'), (error = ''))}><TrashIcon size={15} />Delete</Button>
          {/if}
          {#if scope === 'member'}
            <Button variant="ghost" onclick={() => ((step = 'leave'), (error = ''))}><LogOutIcon size={15} />Leave</Button>
          {/if}
        </span>
      {/if}
      {#if editable}
        <Button onclick={onclose}>Cancel</Button>
        <Button variant="primary" loading={busy} onclick={() => (document.getElementById('space-form') as HTMLFormElement).requestSubmit()}>
          {space ? 'Save' : 'Create space'}
        </Button>
      {:else}
        <Button variant="primary" onclick={onclose}>Done</Button>
      {/if}
    {/if}
  {/snippet}
</Dialog>

<style>
  form {
    display: grid;
    gap: var(--space-4);
  }
  fieldset {
    display: grid;
    gap: var(--space-2);
    margin: 0;
    padding: 0;
    border: 0;
  }
  legend {
    margin-bottom: var(--space-2);
    padding: 0;
    font-weight: 550;
  }
  .member {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 36px;
  }
  .avatar {
    display: grid;
    flex: none;
    place-items: center;
    width: 28px;
    height: 28px;
    border-radius: 50%;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 12px;
    font-weight: 650;
  }
  .who {
    display: flex;
    flex: 1;
    align-items: center;
    gap: var(--space-2);
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .you {
    padding: 0 var(--space-2);
    border-radius: 999px;
    background: var(--surface-2);
    color: var(--muted);
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
  }
  .role {
    color: var(--muted);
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
  }
  button.row-action:hover {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }
  .text,
  .note {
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
  .left {
    display: flex;
    gap: var(--space-1);
    margin-right: auto;
  }
</style>
