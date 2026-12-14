<script lang="ts">
  import CompassIcon from '@lucide/svelte/icons/compass';
  import PlusIcon from '@lucide/svelte/icons/plus';
  import EyeIcon from '@lucide/svelte/icons/eye';
  import LogOutIcon from '@lucide/svelte/icons/log-out';
  import MoonIcon from '@lucide/svelte/icons/moon';
  import SearchIcon from '@lucide/svelte/icons/search';
  import SunIcon from '@lucide/svelte/icons/sun';
  import UploadIcon from '@lucide/svelte/icons/upload';
  import UsersIcon from '@lucide/svelte/icons/users';
  import { APP_NAME } from '../lib/brand';
  import ToastHost from '../lib/components/ToastHost.svelte';
  import { fromInput } from '../lib/dropfiles';
  import { formatBytes } from '../lib/format';
  import { openPicker, registerPicker, uploadPicked, uploadTarget } from '../lib/uploadTarget.svelte';
  import { volumeBase } from '../lib/filesApi';
  import { refreshStatus, serverStatus } from '../lib/status.svelte';
  import { toast } from '../lib/toast.svelte';
  import { findVolume, refreshVolumes, volumes } from '../lib/volumes.svelte';
  import Admin from './pages/Admin.svelte';
  import Files from './pages/Files.svelte';
  import ApproveDevice from './pages/ApproveDevice.svelte';
  import Search from './pages/Search.svelte';
  import Settings from './pages/Settings.svelte';
  import Sync from './pages/Sync.svelte';
  import Transfers from './pages/Transfers.svelte';
  import Trash from './pages/Trash.svelte';
  import UploadPanel from './UploadPanel.svelte';
  import Banner from '../lib/components/Banner.svelte';
  import EmptyState from '../lib/components/EmptyState.svelte';
  import IconButton from '../lib/components/IconButton.svelte';
  import Logo from '../lib/components/Logo.svelte';
  import { match, navigate, router } from '../lib/router.svelte';
  import { logout, session, type User } from '../lib/session.svelte';
  import { theme, toggleTheme } from '../lib/theme.svelte';
  import { GROUP_LABELS, NAV, TABS, tabLabel, type NavItem } from './nav';
  import SpaceDialog from './SpaceDialog.svelte';
  import { directory, getSpace, type DirectoryUser, type Space } from '../lib/spacesApi';
  import { refreshSynced } from '../lib/synced.svelte';
  import { errorMessage } from '../lib/api';

  let { user }: { user: User } = $props();

  const items = $derived(NAV.filter((n) => !n.adminOnly || user.isAdmin));
  const inGroup = (g: NavItem['group']) => items.filter((n) => n.group === g);
  const tabs = $derived(TABS.map((p) => items.find((n) => n.path === p)).filter((n): n is NavItem => !!n));
  const secondary = $derived(inGroup('account'));
  const current = $derived(items.find((n) => router.path === n.path || router.path.startsWith(n.path + '/')));

  $effect(() => {
    if (router.path === '/') navigate('/files', { replace: true });
  });
  $effect(() => {
    const section = space?.name ?? (current ? tabLabel(current) : '');
    const other = onSearch ? 'Search' : approveCode ? 'Connect a device' : '';
    document.title = section || other ? `${section || other} · ${APP_NAME}` : APP_NAME;
  });

  // The folder shown by the file browser, or null in another section:
  // "/files/Docs/2026" → my volume, "Docs/2026"; "/shared/3/Trips" → space 3, "Trips".
  const browse = $derived.by(() => {
    const m = /^\/(?:(files)|shared\/(\d+))(\/.*)?$/.exec(router.path);
    if (!m) return null;
    let path = '';
    try {
      path = (m[3] ?? '').split('/').filter(Boolean).map(decodeURIComponent).join('/');
    } catch {
      // Malformed escape in the URL: show the root.
    }
    return { vol: m[1] ? 'me' : m[2]!, path };
  });
  // "/trash" is my own trash, "/trash/3" the trash of space 3.
  const trashVol = $derived(router.path === '/trash' ? 'me' : (/^\/trash\/(\d+)$/.exec(router.path)?.[1] ?? null));

  // "/devices/approve/K7QD-M2XP": where nook-sync sends the user to confirm a new device.
  const approveCode = $derived(match('/devices/approve/:code', router.path)?.code ?? null);

  const spaces = $derived(volumes.list.filter((v) => v.kind === 'space'));
  /** The shared space on screen (its files or its trash), if any. */
  const space = $derived.by(() => {
    const id = browse?.vol ?? trashVol;
    return id && id !== 'me' ? findVolume(id) : undefined;
  });
  /** What the storage card describes: the space on screen, else my own volume. */
  const shown = $derived(space ?? findVolume('me'));

  refreshVolumes();

  // What changes without me doing anything: spaces I was added to or removed
  // from, and how full the disk is. Looked at when I come back to the tab,
  // and now and then while it stays open.
  function refreshAmbient() {
    refreshVolumes();
    refreshStatus();
    refreshSynced();
  }
  refreshSynced();
  refreshStatus();
  $effect(() => {
    const timer = setInterval(refreshStatus, 5 * 60 * 1000);
    return () => clearInterval(timer);
  });

  // ── Search ─────────────────────────────────────────────────────────────
  const onSearch = $derived(router.path === '/search');
  const searchQuery = $derived(onSearch ? (new URLSearchParams(router.query).get('q') ?? '') : '');
  let term = $state(new URLSearchParams(location.search).get('q') ?? '');
  let searchInput = $state<HTMLInputElement>();
  let searchTimer: ReturnType<typeof setTimeout> | undefined;

  // Leaving the results (by a link, or Back) empties the box.
  $effect(() => {
    if (!onSearch) term = '';
  });

  function runSearch(immediately: boolean) {
    clearTimeout(searchTimer);
    const go = () => {
      const q = term.trim();
      if (!q && !onSearch) return;
      // While typing, keep one history entry for the whole search.
      navigate(`/search?q=${encodeURIComponent(q)}`, { replace: onSearch });
    };
    if (immediately) go();
    else searchTimer = setTimeout(go, 250);
  }

  function searchKey(e: KeyboardEvent) {
    if (e.key === 'Enter') runSearch(true);
    else if (e.key === 'Escape') {
      e.stopPropagation();
      searchInput?.blur();
    }
  }

  function upload() {
    if (!browse || (browse.vol !== 'me' && !space)) {
      // From another section, uploads go to the root of the user's files.
      navigate('/files');
      Object.assign(uploadTarget, { vol: 'me', dir: '', canWrite: true });
    } else if (!uploadTarget.canWrite) {
      toast('You can view this space but not add files to it.', 'error');
      return;
    }
    openPicker();
  }

  function picked(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    uploadPicked(fromInput(input));
    input.value = ''; // so picking the same file again fires a change
  }

  // ── Shared spaces: anyone can make one, and manages what they made ────
  let spaceDialog = $state<{ space: Space | null; users: DirectoryUser[]; canManage: boolean } | null>(null);

  async function openSpace(id: string | null) {
    try {
      const [dir, sp] = await Promise.all([directory(), id ? getSpace(id) : Promise.resolve(null)]);
      spaceDialog = { space: sp, users: dir.users, canManage: id ? !!findVolume(id)?.canManage : true };
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
  }

  function spaceChanged(gone?: boolean) {
    refreshVolumes();
    if (gone) navigate('/files');
  }

  let menuOpen = $state(false);
  let menuEl = $state<HTMLElement>();

  function onWindowClick(e: MouseEvent) {
    if (menuOpen && menuEl && !menuEl.contains(e.target as Node)) menuOpen = false;
  }
  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') menuOpen = false;
    // "/" jumps to the search box, unless the user is typing somewhere.
    if (e.key === '/' && !e.ctrlKey && !e.metaKey && !(e.target as Element).closest('input, textarea, select, dialog')) {
      e.preventDefault();
      searchInput?.focus();
    }
  }
</script>

<svelte:window onclick={onWindowClick} onkeydown={onKeydown} onfocus={refreshAmbient} />

<div class="shell">
  <!-- For keyboard users: past the sidebar and the top bar in one step. A
       button, not a "#content" link: the router would treat that as a page. -->
  <button type="button" class="skip" onclick={() => document.getElementById('content')?.focus()}>Skip to content</button>
  <aside class="sidebar">
    <a class="brand" href="/files">
      <Logo size={30} />
      <span class="brand-text">
        <strong>{APP_NAME}</strong>
        <span class="host">{location.host}</span>
      </span>
    </a>
    <nav class="side-nav" aria-label="Main">
      <span class="nav-label">{GROUP_LABELS.cloud}</span>
      {#each inGroup('cloud') as item (item.path)}
        <a class="nav-item" href={item.path} aria-current={current === item && !space ? 'page' : undefined}>
          <item.icon size={16} />
          <span class="nav-text">{item.label}</span>
        </a>
      {/each}

      <div class="nav-label with-action">
        <span>Spaces</span>
        <button type="button" class="nav-add" aria-label="New shared space" title="New shared space" onclick={() => openSpace(null)}>
          <PlusIcon size={14} />
        </button>
      </div>
      {#each spaces as s (s.id)}
        <a class="nav-item" href={volumeBase(s.id)} title={s.name} aria-current={browse?.vol === s.id ? 'page' : undefined}>
          <span class="space-dot" aria-hidden="true">{s.name.charAt(0).toUpperCase()}</span>
          <span class="nav-text">{s.name}</span>
          {#if !s.canWrite}<span class="nav-note" title="View only"><EyeIcon size={13} aria-label="View only" /></span>{/if}
        </a>
      {:else}
        <button type="button" class="nav-item nav-ghost" onclick={() => openSpace(null)}>
          <UsersIcon size={16} />
          <span class="nav-text">Share a space…</span>
        </button>
      {/each}

      {#each ['sharing', 'devices'] as const as g (g)}
        <span class="nav-label">{GROUP_LABELS[g]}</span>
        {#each inGroup(g) as item (item.path)}
          <a class="nav-item" href={item.path} aria-current={current === item ? 'page' : undefined}>
            <item.icon size={16} />
            <span class="nav-text">{item.label}</span>
          </a>
        {/each}
      {/each}
    </nav>

    <div class="side-foot">
      {#each secondary as item (item.path)}
        <a class="nav-item" href={item.path} aria-current={current === item ? 'page' : undefined}>
          <item.icon size={16} />
          <span class="nav-text">{item.label}</span>
        </a>
      {/each}
      {#if shown}
        {@const u = shown}
        {@const pct = u.quota ? Math.min(100, ((u.used + u.trashUsed) / u.quota) * 100) : 0}
        <div class="storage">
          <div class="storage-head">
            <span class="storage-name">{u.kind === 'space' ? u.name : 'Storage'}</span>
            <span class="tabular">{formatBytes(u.used + u.trashUsed)}</span>
          </div>
          {#if u.quota !== null}
            <progress max={u.quota || 1} value={u.used + u.trashUsed} class:high={pct >= 90}></progress>
            <span class="storage-note tabular">of {formatBytes(u.quota)} · {Math.round(pct)}%</span>
          {:else}
            <span class="storage-note">used · no limit</span>
          {/if}
        </div>
      {/if}
    </div>
  </aside>

  <div class="main">
    <header class="topbar">
      <a class="brand mobile-brand" href="/files" aria-label={APP_NAME}><Logo size={30} /></a>
      <label class="search">
        <SearchIcon size={15} />
        <input
          type="search"
          placeholder="Search files"
          aria-label="Search files"
          bind:this={searchInput}
          bind:value={term}
          oninput={() => runSearch(false)}
          onkeydown={searchKey}
        />
        <kbd>/</kbd>
      </label>
      <div class="actions">
        <button type="button" class="upload" onclick={upload}><UploadIcon size={15} /><span>Upload</span></button>
        <IconButton label={theme.resolved === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'} onclick={toggleTheme}>
          {#if theme.resolved === 'dark'}<SunIcon size={17} />{:else}<MoonIcon size={17} />{/if}
        </IconButton>
        <div class="menu-wrap" bind:this={menuEl}>
          <button
            type="button"
            class="avatar"
            aria-label="Account menu"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onclick={() => (menuOpen = !menuOpen)}
          >
            {user.username.charAt(0).toUpperCase()}
          </button>
          {#if menuOpen}
            <div class="menu" role="menu">
              <div class="menu-head">
                <span class="menu-avatar" aria-hidden="true">{user.username.charAt(0).toUpperCase()}</span>
                <span class="menu-who">
                  <strong>{user.username}</strong>
                  <span>{user.isAdmin ? 'Administrator' : 'Member'}</span>
                </span>
              </div>
              {#each secondary as item (item.path)}
                <a role="menuitem" class="menu-item" href={item.path} onclick={() => (menuOpen = false)}>
                  <item.icon size={15} />
                  {item.label}
                </a>
              {/each}
              <button type="button" role="menuitem" class="menu-item" onclick={logout}>
                <LogOutIcon size={15} />
                Sign out
              </button>
            </div>
          {/if}
        </div>
      </div>
    </header>

    <main class="content" id="content" tabindex="-1">
      {#if serverStatus.diskAlmostFull}
        <Banner
          kind="warning"
          text={user.isAdmin
            ? 'The server’s disk is almost full. Uploads and syncing will start failing soon: free some space (Admin › System has the numbers).'
            : 'The server’s disk is almost full. Uploads and syncing may start failing soon: empty your trash, and tell your administrator.'}
        />
      {/if}
      {#if session.notice}
        <Banner text={session.notice} ondismiss={() => (session.notice = '')} />
      {/if}
      {#if browse}
        <!-- Phones have no sidebar: this is how to reach a shared space there. -->
        <nav class="vol-chips" aria-label="Shared spaces">
          <a href="/files" aria-current={browse.vol === 'me' ? 'page' : undefined}>My files</a>
          {#each spaces as s (s.id)}
            <a href={volumeBase(s.id)} aria-current={browse.vol === s.id ? 'page' : undefined}>{s.name}</a>
          {/each}
          <button type="button" class="chip-add" aria-label="New shared space" onclick={() => openSpace(null)}><PlusIcon size={14} /></button>
        </nav>
      {/if}
      {#if browse?.vol === 'me'}
        <Files vol="me" rootLabel="My files" base="/files" path={browse.path} />
      {:else if browse && space}
        <Files vol={space.id} rootLabel={space.name} base={volumeBase(space.id)} path={browse.path} onmanage={() => openSpace(space.id)} canManage={space.canManage} />
      {:else if browse}
        {#if volumes.loaded}
          <section class="panel">
            <EmptyState title="This shared space is not available" text="It may have been deleted, or you are no longer a member of it.">
              {#snippet icon()}<UsersIcon size={22} />{/snippet}
            </EmptyState>
          </section>
        {/if}
      {:else if onSearch}
        <Search q={searchQuery} />
      {:else if trashVol}
        <Trash vol={trashVol} />
      {:else if router.path === '/sync'}
        <Sync />
      {:else if approveCode}
        <ApproveDevice code={approveCode} />
      {:else if router.path === '/transfers'}
        <Transfers />
      {:else if router.path === '/settings' || router.path.startsWith('/settings/')}
        <Settings />
      {:else if (router.path === '/admin' || router.path.startsWith('/admin/')) && user.isAdmin}
        <Admin />
      {:else if router.path !== '/'}
        <section class="panel">
          <EmptyState title="Page not found" text="This address does not lead anywhere.">
            {#snippet icon()}<CompassIcon size={22} />{/snippet}
          </EmptyState>
        </section>
      {/if}
    </main>
  </div>

  <input class="file-input" type="file" multiple tabindex="-1" aria-hidden="true" use:registerPicker onchange={picked} />
  <button type="button" class="fab" aria-label="Upload files" onclick={upload}><UploadIcon size={20} /></button>
  <UploadPanel />
  <ToastHost />

  {#if spaceDialog}
    <SpaceDialog
      scope="member"
      space={spaceDialog.space}
      users={spaceDialog.users}
      canManage={spaceDialog.canManage}
      onchanged={spaceChanged}
      onclose={() => (spaceDialog = null)}
    />
  {/if}

  <nav class="tabs" aria-label="Main">
    {#each tabs as item (item.path)}
      <a class="tab" href={item.path} aria-current={current === item || (item.path === '/files' && browse) ? 'page' : undefined}>
        <item.icon size={19} />
        {tabLabel(item)}
      </a>
    {/each}
  </nav>
</div>

<style>
  .shell {
    display: grid;
    grid-template-columns: 248px minmax(0, 1fr);
    min-height: 100vh;
    min-height: 100dvh;
  }

  .skip {
    position: fixed;
    top: var(--space-2);
    left: var(--space-2);
    z-index: 100;
    padding: var(--space-2) var(--space-4);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--text);
    font-weight: 550;
    box-shadow: var(--shadow-float);
    transform: translateY(-200%);
  }
  .skip:focus-visible {
    transform: none;
  }
  .content:focus {
    outline: none; /* focused by the skip button only; the page itself is not a control */
  }

  /* Sidebar */
  .sidebar {
    position: sticky;
    top: 0;
    height: 100vh;
    height: 100dvh;
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    padding: var(--space-4) var(--space-3);
    border-right: 1px solid var(--border);
    background: var(--sidebar);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    padding: var(--space-1) var(--space-2) var(--space-2);
    border-radius: var(--radius-s);
    color: inherit;
    text-decoration: none;
  }
  .brand-text {
    display: grid;
    min-width: 0;
    line-height: 1.2;
  }
  .brand-text strong {
    font-size: 15px;
    font-weight: 680;
    letter-spacing: -0.02em;
  }
  .host {
    overflow: hidden;
    color: var(--muted);
    font-size: 12px;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  nav {
    display: grid;
    gap: 1px;
  }
  .side-nav {
    /* minmax(0, …): a long space name is cut with an ellipsis instead of
       widening the column past the sidebar. */
    grid-template-columns: minmax(0, 1fr);
    align-content: start;
    flex: 1;
    /* Many shared spaces scroll here instead of pushing the storage card out. */
    min-height: 0;
    overflow-y: auto;
  }
  .nav-label {
    display: flex;
    align-items: center;
    justify-content: space-between;
    height: 28px;
    margin-top: var(--space-3);
    padding: 0 var(--space-2);
    color: var(--muted);
    font-size: 11px;
    font-weight: 600;
    letter-spacing: 0.06em;
    text-transform: uppercase;
  }
  .side-nav > .nav-label:first-child {
    margin-top: 0;
  }
  .nav-add {
    display: grid;
    place-items: center;
    width: 22px;
    height: 22px;
    padding: 0;
    border: 0;
    border-radius: 6px;
    background: none;
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  .nav-add:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .nav-text {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .nav-note {
    display: inline-flex;
    flex: none;
  }
  .space-dot {
    display: grid;
    flex: none;
    place-items: center;
    width: 18px;
    height: 18px;
    border-radius: 5px;
    background: var(--brand-gradient);
    color: #fff;
    font-size: 10px;
    font-weight: 700;
  }
  .vol-chips {
    display: none;
  }
  .nav-item {
    display: flex;
    flex: none;
    align-items: center;
    gap: var(--space-3);
    width: 100%;
    height: 32px;
    padding: 0 var(--space-2);
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--muted);
    font: inherit;
    font-weight: 500;
    text-align: left;
    text-decoration: none;
    cursor: pointer;
    transition:
      background var(--transition),
      color var(--transition);
  }
  .nav-item:hover {
    background: color-mix(in srgb, var(--text) 5%, transparent);
    color: var(--text);
  }
  .nav-item[aria-current='page'] {
    background: var(--surface);
    color: var(--text);
    font-weight: 600;
    box-shadow:
      var(--shadow-sm),
      inset 0 0 0 1px var(--border);
  }
  .nav-item[aria-current='page'] :global(svg) {
    color: var(--accent);
  }
  .nav-ghost {
    font-style: normal;
  }

  .side-foot {
    display: grid;
    gap: 1px;
  }
  .storage {
    display: grid;
    gap: 6px;
    margin-top: var(--space-2);
    padding: var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
  }
  .storage-head {
    display: flex;
    justify-content: space-between;
    gap: var(--space-2);
    font-size: 13px;
    font-weight: 600;
  }
  .storage-name {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .storage-note {
    color: var(--muted);
    font-size: 12px;
  }
  progress {
    width: 100%;
    height: 6px;
    border: 0;
    border-radius: 3px;
    background: var(--surface-2);
    appearance: none;
    overflow: hidden;
  }
  progress::-webkit-progress-bar {
    background: var(--surface-2);
  }
  progress::-webkit-progress-value {
    background: var(--brand-gradient);
    border-radius: 3px;
  }
  progress::-moz-progress-bar {
    background: var(--brand-gradient);
    border-radius: 3px;
  }
  progress.high::-webkit-progress-value {
    background: var(--danger);
  }
  progress.high::-moz-progress-bar {
    background: var(--danger);
  }
  .file-input {
    display: none;
  }
  .upload {
    display: inline-flex;
    align-items: center;
    gap: var(--space-2);
    height: 36px;
    padding: 0 var(--space-4);
    border: 0;
    border-radius: var(--radius);
    background: var(--accent);
    color: var(--on-accent);
    font-weight: 600;
    box-shadow:
      0 1px 2px rgb(16 18 40 / 0.12),
      inset 0 1px 0 rgb(255 255 255 / 0.12);
    cursor: pointer;
    transition:
      background var(--transition),
      transform var(--transition);
  }
  .upload:hover {
    background: color-mix(in srgb, var(--accent) 88%, var(--text));
  }
  .upload:active {
    transform: translateY(1px);
  }
  .fab {
    display: none;
  }

  /* Top bar */
  .main {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .topbar {
    position: sticky;
    top: 0;
    z-index: 10;
    display: flex;
    align-items: center;
    gap: var(--space-3);
    height: 60px;
    padding: 0 var(--space-8);
    border-bottom: 1px solid color-mix(in srgb, var(--border) 70%, transparent);
    background: color-mix(in srgb, var(--bg) 82%, transparent);
    backdrop-filter: saturate(1.4) blur(12px);
  }
  .mobile-brand {
    display: none;
    padding: 0;
  }
  .search {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    flex: 1;
    min-width: 0;
    max-width: 460px;
    height: 36px;
    padding: 0 var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--muted);
    transition:
      border-color var(--transition),
      box-shadow var(--transition);
  }
  .search input {
    flex: 1;
    width: 0; /* no intrinsic width: the box decides, so phones never overflow */
    min-width: 0;
    border: 0;
    outline: 0;
    background: none;
  }
  .search:focus-within {
    border-color: var(--accent);
    box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 18%, transparent);
  }
  .search input::-webkit-search-cancel-button {
    display: none;
  }
  .search input::placeholder {
    color: var(--muted);
  }
  kbd {
    padding: 0 6px;
    border: 1px solid var(--border);
    border-radius: 5px;
    background: var(--surface-2);
    font: inherit;
    font-size: 11px;
    line-height: 18px;
  }
  .actions {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    margin-left: auto;
  }
  .menu-wrap {
    position: relative;
  }
  .avatar,
  .menu-avatar {
    display: grid;
    flex: none;
    place-items: center;
    width: 32px;
    height: 32px;
    padding: 0;
    border: 0;
    border-radius: 50%;
    background: var(--brand-gradient);
    color: #fff;
    font-weight: 650;
    cursor: pointer;
  }
  .menu {
    position: absolute;
    top: calc(100% + var(--space-2));
    right: 0;
    min-width: 220px;
    padding: var(--space-1);
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-float);
  }
  .menu-head {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    padding: var(--space-2) var(--space-3) var(--space-3);
    margin-bottom: var(--space-1);
    border-bottom: 1px solid var(--border);
  }
  .menu-avatar {
    cursor: default;
  }
  .menu-who {
    display: grid;
    line-height: 1.3;
  }
  .menu-who span {
    color: var(--muted);
    font-size: 12px;
  }
  .menu-item {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    width: 100%;
    height: 34px;
    padding: 0 var(--space-3);
    border: 0;
    border-radius: var(--radius-s);
    background: none;
    color: var(--text);
    text-align: left;
    text-decoration: none;
    cursor: pointer;
  }
  .menu-item:hover {
    background: var(--surface-2);
  }

  /* Content */
  .content {
    display: grid;
    align-content: start;
    gap: var(--space-5);
    width: 100%;
    max-width: 1200px;
    margin: 0 auto;
    padding: var(--space-8);
  }
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
  }

  /* Mobile: the sidebar becomes a bottom tab bar. */
  .tabs {
    display: none;
  }
  @media (max-width: 767px) {
    .shell {
      grid-template-columns: minmax(0, 1fr);
    }
    .sidebar {
      display: none;
    }
    .mobile-brand {
      display: flex;
    }
    .upload {
      display: none;
    }
    /* On phones Upload is a floating button above the tab bar. */
    .fab {
      position: fixed;
      right: var(--space-4);
      bottom: calc(76px + env(safe-area-inset-bottom));
      z-index: 20;
      display: grid;
      place-items: center;
      width: 54px;
      height: 54px;
      border: 0;
      border-radius: 18px;
      background: var(--brand-gradient);
      color: #fff;
      box-shadow: var(--shadow-float);
      cursor: pointer;
    }
    /* While files are selected their action bar sits there instead. */
    :global(.selecting) .fab {
      display: none;
    }
    .topbar {
      padding: 0 var(--space-4);
    }
    .vol-chips {
      display: flex;
      gap: var(--space-2);
      overflow-x: auto;
    }
    .vol-chips a,
    .chip-add {
      flex: none;
      max-width: 60vw;
      padding: 6px var(--space-3);
      overflow: hidden;
      border: 1px solid var(--border);
      border-radius: 999px;
      background: var(--surface);
      color: var(--muted);
      font-weight: 550;
      text-decoration: none;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .chip-add {
      display: grid;
      place-items: center;
      cursor: pointer;
    }
    .vol-chips a[aria-current='page'] {
      border-color: transparent;
      background: var(--accent-soft);
      color: var(--accent);
    }
    kbd {
      display: none;
    }
    .content {
      gap: var(--space-4);
      padding: var(--space-4);
      /* Room for the tab bar and the upload button: the last row of a list
         must be able to scroll clear of both. */
      padding-bottom: calc(150px + env(safe-area-inset-bottom));
    }
    .tabs {
      position: fixed;
      right: 0;
      bottom: 0;
      left: 0;
      z-index: 10;
      display: grid;
      grid-auto-columns: 1fr;
      grid-auto-flow: column;
      gap: 0;
      padding-bottom: env(safe-area-inset-bottom);
      border-top: 1px solid var(--border);
      background: color-mix(in srgb, var(--surface) 90%, transparent);
      backdrop-filter: saturate(1.4) blur(12px);
    }
    .tab {
      display: grid;
      justify-items: center;
      gap: 2px;
      padding: var(--space-2) 0;
      color: var(--muted);
      font-size: 11px;
      font-weight: 550;
      text-decoration: none;
    }
    .tab[aria-current='page'] {
      color: var(--accent);
    }
  }
</style>
