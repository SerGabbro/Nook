<script lang="ts">
  import HistoryIcon from '@lucide/svelte/icons/history';
  import LockIcon from '@lucide/svelte/icons/lock-keyhole';
  import LogOutIcon from '@lucide/svelte/icons/log-out';
  import MonitorIcon from '@lucide/svelte/icons/monitor';
  import RefreshIcon from '@lucide/svelte/icons/refresh-cw';
  import UserIcon from '@lucide/svelte/icons/user-round';
  import { listSessions, revokeOtherSessions, revokeSession, type Session } from '../../lib/accountApi';
  import { ApiError, errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import Input from '../../lib/components/Input.svelte';
  import SegmentedControl from '../../lib/components/SegmentedControl.svelte';
  import SideNav from '../../lib/components/SideNav.svelte';
  import { describeBrowser, formatDate, plural } from '../../lib/format';
  import { router } from '../../lib/router.svelte';
  import { changePassword, logout, session } from '../../lib/session.svelte';
  import { listDevices } from '../../lib/syncApi';
  import { setTheme, theme, type ThemeChoice } from '../../lib/theme.svelte';
  import { toast } from '../../lib/toast.svelte';
  import AuditList from '../AuditList.svelte';

  // Settings: everything about my own account, in three sections with their
  // own addresses. Nothing here touches files.
  const SECTIONS = [
    { href: '/settings', label: 'Account', icon: UserIcon, sub: 'Who you are here, and how Nook looks on your devices.' },
    { href: '/settings/security', label: 'Security', icon: LockIcon, sub: 'Your password, and the browsers signed in to your account.' },
    {
      href: '/settings/activity',
      label: 'Activity',
      icon: HistoryIcon,
      sub: 'What was done with your account, and from where. An entry you do not recognise is a reason to change your password.',
    },
  ];
  const current = $derived(SECTIONS.find((s) => s.href === router.path));

  // ── Password ───────────────────────────────────────────────────────────
  let oldPassword = $state('');
  let next = $state('');
  let repeat = $state('');
  let currentError = $state('');
  let nextError = $state('');
  let formError = $state('');
  let saving = $state(false);

  async function savePassword(e: SubmitEvent) {
    e.preventDefault();
    if (saving) return;
    currentError = nextError = formError = '';
    if (next !== repeat) {
      nextError = 'The two new passwords do not match.';
      return;
    }
    saving = true;
    try {
      await changePassword(oldPassword, next);
      oldPassword = next = repeat = '';
      toast('Password changed. Every other browser was signed out.');
      loadSessions();
    } catch (err) {
      if (err instanceof ApiError && err.code === 'wrong_password') currentError = err.message;
      else if (err instanceof ApiError && err.code === 'weak_password') nextError = err.message;
      else formError = errorMessage(err);
    } finally {
      saving = false;
    }
  }

  // ── Theme ──────────────────────────────────────────────────────────────
  const THEMES: { value: ThemeChoice; label: string }[] = [
    { value: 'system', label: 'System' },
    { value: 'light', label: 'Light' },
    { value: 'dark', label: 'Dark' },
  ];

  // ── Sessions ───────────────────────────────────────────────────────────
  let sessions = $state<Session[] | null>(null);
  let sessionsError = $state('');
  let busy = $state(''); // the session being signed out, or "others"

  async function loadSessions() {
    try {
      sessions = (await listSessions()).sessions;
      sessionsError = '';
    } catch (e) {
      sessions = sessions ?? [];
      sessionsError = errorMessage(e);
    }
  }
  loadSessions();

  const others = $derived((sessions ?? []).filter((s) => !s.current).length);

  async function signOut(s: Session) {
    busy = s.id;
    try {
      await revokeSession(s.id);
      toast('That browser was signed out.');
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    busy = '';
    await loadSessions();
  }

  async function signOutOthers() {
    busy = 'others';
    try {
      const { revoked } = await revokeOtherSessions();
      toast(`Signed out ${plural(revoked, 'other browser')}.`);
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    busy = '';
    await loadSessions();
  }

  // ── Devices ────────────────────────────────────────────────────────────
  let devices = $state<number | null>(null);
  listDevices()
    .then((d) => (devices = d.devices.length))
    .catch(() => {});
</script>

<div class="settings">
  <header class="page-head">
    <span class="eyebrow">Settings</span>
    <h1>{current?.label ?? 'Settings'}</h1>
    <p class="sub">{current?.sub ?? 'This address does not lead anywhere. Pick a section.'}</p>
  </header>

  <div class="layout">
    <SideNav label="Settings sections" items={SECTIONS} current={current?.href} />

    <div class="pane">
      {#if router.path === '/settings'}
        <section class="card">
          <div class="profile">
            <span class="avatar" aria-hidden="true">{session.user?.username.charAt(0).toUpperCase()}</span>
            <div class="text">
              <span class="name">{session.user?.username}</span>
              <span class="note">{session.user?.isAdmin ? 'Administrator' : 'Member'}</span>
            </div>
            <Button onclick={logout}><LogOutIcon size={15} />Sign out</Button>
          </div>
        </section>

        <section class="card">
          <div class="setting">
            <div class="card-head">
              <h2>Theme</h2>
              <p class="note">“System” follows your device’s light or dark setting. The choice is saved to your account.</p>
            </div>
            <SegmentedControl label="Theme" value={theme.choice} options={THEMES} onchange={setTheme} />
          </div>
        </section>

        <section class="card">
          <div class="setting">
            <div class="card-head">
              <h2>Sync devices</h2>
              <p class="note">
                {#if devices === null}
                  Computers that keep folders in sync with this server.
                {:else if devices === 0}
                  No computer is connected yet.
                {:else}
                  {plural(devices, 'computer')} connected. Changing your password does not disconnect them.
                {/if}
              </p>
            </div>
            <a class="link" href="/sync"><RefreshIcon size={14} />Manage on the Sync page</a>
          </div>
        </section>
      {:else if router.path === '/settings/security'}
        <section class="card">
          <div class="card-head">
            <h2>Password</h2>
            <p class="note">Changing it signs you out of every other browser. Sync devices stay connected.</p>
          </div>
          <form onsubmit={savePassword}>
            <!-- Lets password managers attach the new password to the right account. -->
            <input class="offscreen" type="text" name="username" autocomplete="username" value={session.user?.username ?? ''} readonly tabindex="-1" aria-hidden="true" />
            <Input label="Current password" name="current-password" type="password" autocomplete="current-password" bind:value={oldPassword} error={currentError} required />
            <Input
              label="New password"
              name="new-password"
              type="password"
              autocomplete="new-password"
              bind:value={next}
              error={nextError}
              hint="At least 8 characters, and not a common one."
              required
            />
            <Input label="Repeat the new password" name="repeat-password" type="password" autocomplete="new-password" bind:value={repeat} required />
            {#if formError}<p class="error" role="alert">{formError}</p>{/if}
            <div><Button type="submit" variant="primary" loading={saving}>Change password</Button></div>
          </form>
        </section>

        <section class="card">
          <div class="setting">
            <div class="card-head">
              <h2>Signed-in browsers</h2>
              <p class="note">Where your account is signed in right now. Sign out any you do not recognise, then change your password.</p>
            </div>
            {#if others > 0}
              <Button loading={busy === 'others'} onclick={signOutOthers}>Sign out everywhere else</Button>
            {/if}
          </div>
          {#if sessions === null}
            <div class="bone" aria-busy="true" aria-label="Loading"></div>
          {:else if sessionsError}
            <p class="error" role="alert">{sessionsError}</p>
          {:else}
            <ul class="list">
              {#each sessions as s (s.id)}
                <li>
                  <span class="tile" aria-hidden="true"><MonitorIcon size={16} /></span>
                  <div class="text">
                    <span class="name">
                      {describeBrowser(s.userAgent)}
                      {#if s.current}<span class="badge">This browser</span>{/if}
                    </span>
                    <span class="note tabular">{s.ip} · last used {formatDate(s.lastSeenAt * 1000)} · signed in {formatDate(s.createdAt * 1000)}</span>
                  </div>
                  {#if !s.current}
                    <Button loading={busy === s.id} onclick={() => signOut(s)}>Sign out</Button>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>
      {:else if router.path === '/settings/activity'}
        <AuditList all={false} />
      {/if}
    </div>
  </div>
</div>

<style>
  .settings {
    display: grid;
    gap: var(--space-6);
    min-width: 0;
  }
  .page-head {
    display: grid;
    gap: var(--space-1);
  }
  .eyebrow {
    color: var(--muted);
    font-size: 12px;
    font-weight: 600;
  }
  h1 {
    margin: 0;
    font-size: var(--title-size);
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  .sub {
    max-width: 72ch;
    margin: 0;
    color: var(--muted);
  }
  .layout {
    display: grid;
    grid-template-columns: 196px minmax(0, 1fr);
    align-items: start;
    gap: var(--space-6);
  }
  .pane {
    display: grid;
    gap: var(--space-4);
    min-width: 0;
    max-width: 760px;
  }
  .profile {
    display: flex;
    align-items: center;
    gap: var(--space-4);
  }
  .avatar {
    display: grid;
    flex: none;
    place-items: center;
    width: 48px;
    height: 48px;
    border-radius: 50%;
    background: var(--brand-gradient);
    color: #fff;
    font-size: 19px;
    font-weight: 650;
  }
  .profile .name {
    font-size: 16px;
    font-weight: 620;
  }
  h2 {
    margin: 0;
    font-size: 14px;
    font-weight: 650;
  }
  .card {
    display: grid;
    gap: var(--space-4);
    padding: var(--space-5);
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
  }
  .card-head {
    display: grid;
    gap: 2px;
  }
  /* What a setting is on the left, its control on the right. */
  .setting {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3) var(--space-6);
  }
  .setting > :global(:last-child:not(:first-child)) {
    flex: none;
  }
  form {
    display: grid;
    gap: var(--space-4);
    max-width: 380px;
  }
  .note {
    max-width: 72ch;
    margin: 0;
    color: var(--muted);
  }
  .error {
    margin: 0;
    color: var(--danger);
  }
  .list {
    display: grid;
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .list li {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    padding: var(--space-3) 0;
    border-top: 1px solid var(--border);
  }
  .list li:last-child {
    padding-bottom: 0;
  }
  .tile {
    display: grid;
    flex: none;
    place-items: center;
    width: 30px;
    height: 30px;
    border-radius: var(--radius-s);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .text {
    display: grid;
    flex: 1;
    min-width: 0;
    line-height: 1.35;
  }
  .name {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-1) var(--space-2);
    font-weight: 550;
  }
  .text .note {
    font-size: 12px;
  }
  .badge {
    padding: 0 var(--space-2);
    border-radius: 999px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
  }
  .link {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 6px;
    font-weight: 550;
    text-decoration: none;
  }
  .link:hover {
    text-decoration: underline;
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
  @media (max-width: 1023px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
      gap: var(--space-4);
    }
    .pane {
      max-width: none;
    }
  }
  @media (max-width: 767px) {
    .setting {
      flex-direction: column;
      align-items: flex-start;
    }
  }
</style>
