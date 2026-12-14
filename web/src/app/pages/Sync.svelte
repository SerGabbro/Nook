<script lang="ts">
  import FolderIcon from '@lucide/svelte/icons/folder-sync';
  import LaptopIcon from '@lucide/svelte/icons/laptop';
  import MonitorIcon from '@lucide/svelte/icons/monitor';
  import PauseIcon from '@lucide/svelte/icons/pause';
  import PencilIcon from '@lucide/svelte/icons/pencil';
  import PlayIcon from '@lucide/svelte/icons/play';
  import PlusIcon from '@lucide/svelte/icons/plus';
  import RefreshIcon from '@lucide/svelte/icons/refresh-cw';
  import AlertIcon from '@lucide/svelte/icons/triangle-alert';
  import UnplugIcon from '@lucide/svelte/icons/unplug';
  import XIcon from '@lucide/svelte/icons/x';
  import { onDestroy } from 'svelte';
  import { errorMessage } from '../../lib/api';
  import Button from '../../lib/components/Button.svelte';
  import CopyField from '../../lib/components/CopyField.svelte';
  import Dialog from '../../lib/components/Dialog.svelte';
  import EmptyState from '../../lib/components/EmptyState.svelte';
  import FileIcon from '../../lib/components/FileIcon.svelte';
  import FolderPicker from '../../lib/components/FolderPicker.svelte';
  import Input from '../../lib/components/Input.svelte';
  import Select from '../../lib/components/Select.svelte';
  import { baseName, folderUrl, parentPath } from '../../lib/filesApi';
  import { formatDate, plural } from '../../lib/format';
  import { navigate } from '../../lib/router.svelte';
  import { setSynced } from '../../lib/synced.svelte';
  import {
    addFolder,
    ago,
    listConflicts,
    listDevices,
    localPath,
    pauseFolder,
    removeFolder,
    renameDevice,
    resolveConflict,
    resumeFolder,
    revokeDevice,
    type Conflict,
    type Device,
    type SyncFolder,
  } from '../../lib/syncApi';
  import { toast } from '../../lib/toast.svelte';
  import { findVolume, volumes } from '../../lib/volumes.svelte';

  // Everything about sync is set up here; the program on the device has no
  // settings of its own. The page is organised by folder: one folder of the
  // server can be kept on several computers, and that is what you see first.
  // The page polls, so what devices report shows up without a reload.

  let devices = $state<Device[] | null>(null); // null while the first load is running
  let conflicts = $state<Conflict[]>([]);
  let serverUrl = $state(location.origin);
  let loadError = $state('');

  async function load() {
    try {
      const [d, c] = await Promise.all([listDevices(), listConflicts()]);
      devices = d.devices;
      serverUrl = d.serverUrl;
      conflicts = c.conflicts;
      loadError = '';
      setSynced(d.devices);
    } catch (e) {
      // A failed refresh keeps what is on screen; only the first load shows the error.
      if (devices === null) {
        devices = [];
        loadError = errorMessage(e);
      }
    }
  }
  load();
  const timer = setInterval(() => {
    if (document.visibilityState === 'visible' && !document.querySelector('dialog[open]')) load();
  }, 5000);
  onDestroy(() => clearInterval(timer));

  /** Runs one action, says what went wrong, and refreshes either way. */
  async function run(action: () => Promise<unknown>, done = '') {
    try {
      await action();
      if (done) toast(done);
    } catch (e) {
      toast(errorMessage(e), 'error');
    }
    await load();
  }

  // ── Folders, each with the computers that keep it ──────────────────────
  type Group = { key: string; vol: string; volName: string; remotePath: string; available: boolean; on: { d: Device; f: SyncFolder }[] };
  const folderKey = (vol: string, path: string) => `${vol}\n${path}`;
  const groups = $derived.by(() => {
    const map = new Map<string, Group>();
    for (const d of devices ?? []) {
      for (const f of d.folders) {
        const key = folderKey(f.vol, f.remotePath);
        let g = map.get(key);
        if (!g) {
          g = { key, vol: f.vol, volName: f.volName, remotePath: f.remotePath, available: f.available, on: [] };
          map.set(key, g);
        }
        g.on.push({ d, f });
        g.available &&= f.available;
      }
    }
    return [...map.values()].sort((a, b) => remoteText(a.vol, a.volName, a.remotePath).localeCompare(remoteText(b.vol, b.volName, b.remotePath)));
  });

  // ── Wording ────────────────────────────────────────────────────────────
  const volLabel = (vol: string, name: string) => (vol === 'me' ? 'My files' : name);
  function remoteText(vol: string, volName: string, remotePath: string): string {
    const root = volLabel(vol, volName);
    return remotePath ? `${root} / ${remotePath.split('/').join(' / ')}` : root;
  }
  const folderTitle = (g: Group) => (g.remotePath ? baseName(g.remotePath) : volLabel(g.vol, g.volName));
  const folderWhere = (g: Group) => (g.remotePath ? remoteText(g.vol, g.volName, parentPath(g.remotePath)) : g.vol === 'me' ? 'Everything in My files' : 'The whole space');

  type Tone = 'ok' | 'busy' | 'off' | 'bad';
  function folderState(d: Device, f: SyncFolder): { tone: Tone; text: string } {
    if (!f.available) return { tone: 'bad', text: 'Stopped: you can no longer change this shared space' };
    if (f.paused && f.pausedReason === 'safety_brake') return { tone: 'bad', text: 'Stopped by the safety brake' };
    if (f.paused && f.pausedReason === 'access_removed') return { tone: 'off', text: 'Paused when your access was removed. Resume to sync again.' };
    if (f.paused) return { tone: 'off', text: 'Paused' };
    const synced = f.lastSyncAt ? `synced ${ago(f.lastSyncAt)}` : 'not synced yet';
    if (!d.online) return { tone: 'off', text: `Offline · ${synced}` };
    const st = f.status;
    if (!st) return { tone: 'busy', text: 'Waiting for the device to start' };
    if (st.state === 'error') return { tone: 'bad', text: `Problem: ${st.lastError || 'the device reported an error'}` };
    if (st.state === 'syncing') return { tone: 'busy', text: st.pending > 0 ? `Syncing · ${plural(st.pending, 'item')} left` : 'Syncing' };
    return { tone: 'ok', text: `Up to date · ${synced}` };
  }
  /** The folder as a whole: the worst of its computers. */
  function groupTone(g: Group): Tone {
    const tones = g.on.map(({ d, f }) => folderState(d, f).tone);
    for (const t of ['bad', 'busy', 'ok'] as const) if (tones.includes(t)) return t;
    return 'off';
  }
  const skipped = (f: SyncFolder) => f.status?.skipped ?? [];
  const deviceIcon = (d: Device) => (d.platform === 'windows' ? MonitorIcon : LaptopIcon);

  const braked = $derived((devices ?? []).flatMap((d) => d.folders.filter((f) => f.paused && f.pausedReason === 'safety_brake').map((f) => ({ d, f }))));

  // ── Connect a device ───────────────────────────────────────────────────
  let connecting = $state<{ code: string } | null>(null);
  const command = $derived(`nook-sync up ${serverUrl}`);

  function openCode(e: SubmitEvent) {
    e.preventDefault();
    const code = connecting?.code.trim();
    if (!code) return;
    connecting = null;
    navigate(`/devices/approve/${encodeURIComponent(code)}`);
  }

  // ── Sync a folder on one or more computers ─────────────────────────────
  let adding = $state<{
    /** Chosen from a folder card: the folder is given, only computers are picked. */
    fixed: boolean;
    vol: string;
    dir: string | null;
    picked: number[];
    local: string;
    typed: boolean;
    error: string;
    busy: boolean;
  } | null>(null);
  const writable = $derived(volumes.list.filter((v) => v.canWrite));
  const pickLabel = (id: string) => (id === 'me' ? 'My files' : (findVolume(id)?.name ?? 'Shared space'));

  /** Computers that already keep the chosen folder. */
  const already = $derived.by(() => {
    const a = adding;
    if (!a || a.dir === null) return new Set<number>();
    const g = groups.find((x) => x.key === folderKey(a.vol, a.dir ?? ''));
    return new Set(g?.on.map(({ d }) => d.id) ?? []);
  });

  function startAdd(g: Group | null, device: Device | null = null) {
    const free = (devices ?? []).filter((d) => !g?.on.some((x) => x.d.id === d.id));
    adding = {
      fixed: !!g,
      vol: g?.vol ?? 'me',
      dir: g ? g.remotePath : null,
      // One computer to choose from, or a given one: ticked already.
      picked: device ? [device.id] : free.length === 1 && free[0] ? [free[0].id] : [],
      local: g ? (g.on[0]?.f.localDir ?? '') : '',
      typed: !!g,
      error: '',
      busy: false,
    };
  }

  // The local name follows the chosen folder until the user types their own.
  $effect(() => {
    const a = adding;
    if (!a || a.typed || a.dir === null) return;
    a.local = a.dir ? baseName(a.dir) : a.vol === 'me' ? 'Files' : (findVolume(a.vol)?.name ?? 'Shared');
  });

  function togglePick(id: number) {
    const a = adding;
    if (!a) return;
    a.picked = a.picked.includes(id) ? a.picked.filter((x) => x !== id) : [...a.picked, id];
  }

  async function confirmAdd(e: SubmitEvent) {
    e.preventDefault();
    const a = adding;
    if (!a || a.busy) return;
    if (a.dir === null) {
      a.error = 'Choose the folder to sync.';
      return;
    }
    const targets = (devices ?? []).filter((d) => a.picked.includes(d.id) && !already.has(d.id));
    if (targets.length === 0) {
      a.error = 'Choose at least one computer.';
      return;
    }
    a.busy = true;
    a.error = '';
    const failed: string[] = [];
    for (const d of targets) {
      try {
        await addFolder(d.id, a.vol, a.dir, a.local.trim());
      } catch (err) {
        failed.push(`${d.name}: ${errorMessage(err)}`);
      }
    }
    if (failed.length === 0) {
      adding = null;
      toast(
        targets.length === 1
          ? 'Folder added. The computer starts syncing it as soon as it is online.'
          : `Folder added to ${targets.length} computers. Each starts syncing as soon as it is online.`,
      );
    } else {
      // The ones that worked now show as "already syncing".
      a.error = failed.join(' ');
      a.busy = false;
    }
    load();
  }

  // ── Rename / disconnect a device, stop syncing a folder ────────────────
  let renaming = $state<{ device: Device; name: string; error: string; busy: boolean } | null>(null);
  let revoking = $state<Device | null>(null);
  let removing = $state<{ d: Device; f: SyncFolder } | null>(null);

  // The dialog's variable is cleared first (that closes it), so what the
  // action needs is taken out before.
  function confirmRevoke() {
    const d = revoking;
    revoking = null;
    if (d) run(() => revokeDevice(d.id), `${d.name} disconnected.`);
  }
  function confirmRemove() {
    const target = removing;
    removing = null;
    if (target) run(() => removeFolder(target.f.id), 'Stopped syncing. The files were kept on both sides.');
  }

  async function confirmRename(e: SubmitEvent) {
    e.preventDefault();
    const r = renaming;
    if (!r || r.busy) return;
    r.busy = true;
    try {
      await renameDevice(r.device.id, r.name);
      renaming = null;
    } catch (err) {
      r.error = errorMessage(err);
      r.busy = false;
    }
    load();
  }
</script>

<div class="head">
  <div>
    <h1>Sync</h1>
    <p class="sub">Keep folders of this server on your computers. One folder can live on several computers: they all stay the same.</p>
  </div>
  <div class="head-actions">
    <Button onclick={() => (connecting = { code: '' })}><PlusIcon size={15} />Connect a device</Button>
    {#if devices && devices.length > 0}
      <Button variant="primary" onclick={() => startAdd(null)}><RefreshIcon size={15} />Sync a folder</Button>
    {/if}
  </div>
</div>

{#each braked as { d, f } (f.id)}
  <div class="warning" role="alert">
    <AlertIcon size={18} />
    <div>
      <strong>Sync of “{f.localDir}” on {d.name} was stopped for safety.</strong>
      <p>
        The device was about to delete most of this folder’s files from the server. That is what a missing or unmounted drive looks like. If you
        really removed them, resume and the deletions go ahead (into the trash). If not, fix the folder on the device first.
      </p>
    </div>
    <Button onclick={() => run(() => resumeFolder(f.id), 'Resumed.')}>Resume</Button>
  </div>
{/each}

{#if conflicts.length > 0}
  <section class="panel" aria-labelledby="conflicts-title">
    <header class="section-head">
      <h2 id="conflicts-title">{plural(conflicts.length, 'conflict')} to settle</h2>
      <p>The same file was changed in two places. Both versions were kept; choose what stays.</p>
    </header>
    <ul>
      {#each conflicts as c (c.id)}
        <li class="conflict">
          <FileIcon name={c.path} isDir={false} />
          <div class="text">
            <a class="name" href={folderUrl(c.vol, parentPath(c.path))}>{baseName(c.path)}</a>
            <span class="meta">
              {volLabel(c.vol, c.volName)}{parentPath(c.path) ? ` / ${parentPath(c.path).split('/').join(' / ')}` : ''} · changed on {c.device ||
                'a device'} · {formatDate(c.createdAt * 1000)}
            </span>
          </div>
          <div class="choices">
            <Button onclick={() => run(() => resolveConflict(c.id, 'server'), 'Kept the server’s version. The other is in the trash.')}>Keep server version</Button>
            <Button onclick={() => run(() => resolveConflict(c.id, 'device'), 'Kept the device’s version. The other is in the trash.')}>Keep device version</Button>
            <Button variant="ghost" onclick={() => run(() => resolveConflict(c.id, 'both'), 'Kept both files.')}>Keep both</Button>
          </div>
        </li>
      {/each}
    </ul>
  </section>
{/if}

{#if devices === null}
  <section class="panel" aria-busy="true" aria-label="Loading">
    {#each [0, 1] as i (i)}
      <div class="row"><span class="bone tile"></span><span class="bone line"></span></div>
    {/each}
  </section>
{:else if loadError}
  <section class="panel">
    <EmptyState title="Your devices could not be loaded" text={loadError}>
      {#snippet icon()}<AlertIcon size={22} />{/snippet}
    </EmptyState>
  </section>
{:else if devices.length === 0}
  <section class="panel">
    <EmptyState title="No devices connected" text="Install nook-sync on a computer, run the command below there, and approve it in your browser.">
      {#snippet icon()}<RefreshIcon size={22} />{/snippet}
    </EmptyState>
    <div class="setup"><CopyField value={command} label="Command to run on the device" /></div>
  </section>
{:else}
  <h2 class="section-title">Synced folders <span class="count">{groups.length}</span></h2>
  {#if groups.length === 0}
    <section class="panel">
      <EmptyState title="Nothing is synced yet" text="Choose a folder of this server and the computers that should keep it. The same folder can go on as many as you like.">
        {#snippet icon()}<FolderIcon size={22} />{/snippet}
      </EmptyState>
      <div class="empty-action"><Button variant="primary" onclick={() => startAdd(null)}><RefreshIcon size={15} />Sync a folder</Button></div>
    </section>
  {:else}
    <div class="folders">
      {#each groups as g (g.key)}
        {@const tone = groupTone(g)}
        {@const free = devices.filter((d) => !g.on.some((x) => x.d.id === d.id))}
        <section class="panel folder">
          <header class="folder-head">
            <span class="tile {tone}" aria-hidden="true"><FolderIcon size={17} /></span>
            <div class="text">
              <span class="name">
                {#if g.available}<a href={folderUrl(g.vol, g.remotePath)}>{folderTitle(g)}</a>{:else}{folderTitle(g)}{/if}
              </span>
              <span class="meta">{folderWhere(g)} · on {plural(g.on.length, 'computer')}</span>
            </div>
            {#if g.available && free.length > 0}
              <Button onclick={() => startAdd(g)}><PlusIcon size={15} />Add computer</Button>
            {/if}
          </header>
          <ul>
            {#each g.on as { d, f } (f.id)}
              {@const st = folderState(d, f)}
              {@const Icon = deviceIcon(d)}
              <li class="row">
                <span class="dev" aria-hidden="true"><Icon size={15} /><span class="dot" class:on={d.online}></span></span>
                <div class="text">
                  <span class="name">{d.name} <span class="local">{localPath(d.platform, f.localDir)}</span></span>
                  <span class="meta {st.tone}">
                    {st.text}{#if skipped(f).length > 0}<span class="skipped" title={skipped(f).join('\n')}
                        >{' · '}{plural(skipped(f).length, 'name')} cannot be synced: {skipped(f).slice(0, 3).join(', ')}{skipped(f).length > 3 ? '…' : ''}</span
                      >{/if}
                  </span>
                </div>
                {#if f.paused}
                  {#if f.available}
                    <button type="button" class="row-action" aria-label="Resume {f.localDir} on {d.name}" title="Resume" onclick={() => run(() => resumeFolder(f.id))}>
                      <PlayIcon size={15} />
                    </button>
                  {/if}
                {:else}
                  <button type="button" class="row-action" aria-label="Pause {f.localDir} on {d.name}" title="Pause" onclick={() => run(() => pauseFolder(f.id))}>
                    <PauseIcon size={15} />
                  </button>
                {/if}
                <button type="button" class="row-action danger" aria-label="Stop syncing {f.localDir} on {d.name}" title="Stop syncing here" onclick={() => (removing = { d, f })}>
                  <XIcon size={15} />
                </button>
              </li>
            {/each}
          </ul>
        </section>
      {/each}
    </div>
  {/if}

  <h2 class="section-title">Computers <span class="count">{devices.length}</span></h2>
  <section class="panel">
    <ul>
      {#each devices as d (d.id)}
        {@const Icon = deviceIcon(d)}
        <li class="row device">
          <span class="tile" aria-hidden="true"><Icon size={16} /></span>
          <div class="text">
            <span class="name">{d.name}</span>
            <span class="meta">
              <span class="dot" class:on={d.online}></span>
              {d.online ? 'Connected' : d.lastSeenAt ? `Last seen ${ago(d.lastSeenAt)}` : 'Not seen yet'} · {d.platform}{d.version ? ` · ${d.version}` : ''} · {d
                .folders.length === 0
                ? 'no folders'
                : plural(d.folders.length, 'folder')}
            </span>
          </div>
          <Button variant="ghost" onclick={() => startAdd(null, d)}><PlusIcon size={15} />Add folder</Button>
          <button type="button" class="row-action" aria-label="Rename {d.name}" title="Rename" onclick={() => (renaming = { device: d, name: d.name, error: '', busy: false })}>
            <PencilIcon size={15} />
          </button>
          <button type="button" class="row-action danger" aria-label="Disconnect {d.name}" title="Disconnect" onclick={() => (revoking = d)}>
            <UnplugIcon size={15} />
          </button>
        </li>
      {/each}
    </ul>
  </section>
{/if}

{#if connecting}
  {@const c = connecting}
  <Dialog size="l" title="Connect a device" onclose={() => (connecting = null)}>
    <ol class="steps">
      <li>Install <strong>nook-sync</strong> on the computer (Linux or Windows). It must be on your Tailscale network.</li>
      <li>
        Run this there:
        <CopyField value={command} label="Command to run on the device" />
      </li>
      <li>It opens this site with a code. Check the code against the terminal and confirm.</li>
    </ol>
    <form id="code-form" class="code-form" onsubmit={openCode}>
      <Input label="No browser on that computer? Type its code here" name="device-code" bind:value={c.code} hint="Eight characters, like K7QD-M2XP." />
    </form>
    {#snippet actions()}
      <Button onclick={() => (connecting = null)}>Close</Button>
      <Button variant="primary" disabled={!c.code.trim()} onclick={() => (document.getElementById('code-form') as HTMLFormElement).requestSubmit()}>
        Continue with the code
      </Button>
    {/snippet}
  </Dialog>
{/if}

{#if adding}
  {@const a = adding}
  {@const count = a.picked.filter((id) => !already.has(id)).length}
  <Dialog size="l" title={a.fixed && a.dir !== null ? `Sync “${a.dir ? baseName(a.dir) : pickLabel(a.vol)}” on more computers` : 'Sync a folder'} onclose={() => (adding = null)}>
    <form id="add-form" onsubmit={confirmAdd}>
      {#if !a.fixed}
        <div class="labelled">
          <span class="label">Folder on the server</span>
          {#if writable.length > 1}
            <Select label="Volume" bind:value={a.vol} options={writable.map((v) => ({ value: v.id, label: pickLabel(v.id) }))} onchange={() => (a.dir = null)} />
          {/if}
          <div class="tree">
            {#key a.vol}
              <FolderPicker vol={a.vol} label={pickLabel(a.vol)} bind:selected={a.dir} startOpen />
            {/key}
          </div>
        </div>
      {/if}
      <fieldset class="labelled">
        <legend class="label">On these computers</legend>
        <div class="picks">
          {#each devices ?? [] as d (d.id)}
            {@const has = already.has(d.id)}
            {@const Icon = deviceIcon(d)}
            <label class="pick" class:on={has || a.picked.includes(d.id)} class:has>
              <input type="checkbox" checked={has || a.picked.includes(d.id)} disabled={has} onchange={() => togglePick(d.id)} />
              <Icon size={15} />
              <span class="pick-name">{d.name}</span>
              <span class="pick-note">{has ? 'already syncing' : d.online ? 'online' : 'offline'}</span>
            </label>
          {/each}
        </div>
      </fieldset>
      <Input
        label="Folder name on the computers"
        name="local-dir"
        bind:value={() => a.local, (v) => ((a.local = v), (a.typed = true))}
        hint={a.local.trim() ? `It will be ~/Nook/${a.local.trim()} (on Windows, %USERPROFILE%\\Nook\\${a.local.trim()}).` : 'A folder inside the Nook folder of each computer.'}
        error={a.error}
        required
      />
      <p class="note">
        If that folder already has files on a computer, they are merged: identical files are matched, different ones are kept side by side as
        conflicts. Nothing is overwritten.
      </p>
    </form>
    {#snippet actions()}
      <Button onclick={() => (adding = null)}>Cancel</Button>
      <Button
        variant="primary"
        loading={a.busy}
        disabled={a.dir === null || !a.local.trim() || count === 0}
        onclick={() => (document.getElementById('add-form') as HTMLFormElement).requestSubmit()}
      >
        {count > 1 ? `Sync on ${count} computers` : 'Sync folder'}
      </Button>
    {/snippet}
  </Dialog>
{/if}

{#if renaming}
  {@const r = renaming}
  <Dialog size="s" title="Rename device" onclose={() => (renaming = null)}>
    <form id="rename-form" onsubmit={confirmRename}>
      <Input label="Name" name="device-name" bind:value={r.name} error={r.error} required autofocus />
    </form>
    {#snippet actions()}
      <Button onclick={() => (renaming = null)}>Cancel</Button>
      <Button variant="primary" loading={r.busy} onclick={() => (document.getElementById('rename-form') as HTMLFormElement).requestSubmit()}>Save</Button>
    {/snippet}
  </Dialog>
{/if}

{#if revoking}
  {@const d = revoking}
  <Dialog size="s" title="Disconnect {d.name}?" onclose={() => (revoking = null)}>
    <p class="dialog-text">
      It stops syncing at once and can no longer reach this server. The files already on it stay there, and so do the files here. To use it
      again, run <code>nook-sync up</code> on it.
    </p>
    {#snippet actions()}
      <Button onclick={() => (revoking = null)}>Cancel</Button>
      <Button variant="danger" onclick={confirmRevoke}>Disconnect</Button>
    {/snippet}
  </Dialog>
{/if}

{#if removing}
  {@const { d, f } = removing}
  <Dialog title="Stop syncing “{f.localDir}” on {d.name}?" onclose={() => (removing = null)}>
    <p class="dialog-text">
      {d.name} will no longer keep <strong>{localPath(d.platform, f.localDir)}</strong> the same as
      <strong>{remoteText(f.vol, f.volName, f.remotePath)}</strong>. Other computers carry on. Nothing is deleted: the files stay on the device and on
      the server, and from then on change separately.
    </p>
    {#snippet actions()}
      <Button onclick={() => (removing = null)}>Cancel</Button>
      <Button variant="primary" onclick={confirmRemove}>Stop syncing</Button>
    {/snippet}
  </Dialog>
{/if}

<style>
  .head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-4);
  }
  .head-actions {
    display: flex;
    flex: none;
    gap: var(--space-2);
  }
  h1 {
    margin: 0;
    font-size: var(--title-size);
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  .sub {
    max-width: 62ch;
    margin: var(--space-1) 0 0;
    color: var(--muted);
  }
  .panel {
    border: 1px solid var(--border);
    border-radius: var(--radius-l);
    background: var(--surface);
    box-shadow: var(--shadow-sm);
    overflow: clip;
  }
  .section-title {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    margin: var(--space-2) 0 calc(-1 * var(--space-2));
    font-size: 15px;
    font-weight: 650;
    letter-spacing: -0.01em;
  }
  .count {
    padding: 0 7px;
    border-radius: 999px;
    background: var(--surface-2);
    color: var(--muted);
    font-size: 12px;
    font-weight: 600;
    line-height: 20px;
  }
  .folders {
    display: grid;
    gap: var(--space-3);
  }
  .folder-head {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 64px;
    padding: var(--space-3) var(--space-3) var(--space-3) var(--space-4);
    border-bottom: 1px solid var(--border);
  }
  .folder-head .name {
    font-size: 15px;
    font-weight: 600;
  }
  .empty-action {
    display: flex;
    justify-content: center;
    margin-top: calc(-1 * var(--space-8));
    padding-bottom: var(--space-10);
  }
  .dev {
    position: relative;
    display: grid;
    flex: none;
    place-items: center;
    width: 30px;
    height: 30px;
    border-radius: var(--radius-s);
    background: var(--surface-2);
    color: var(--muted);
  }
  .dev .dot {
    position: absolute;
    right: -2px;
    bottom: -2px;
    width: 10px;
    height: 10px;
    margin: 0;
    border: 2px solid var(--surface);
  }
  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .warning {
    display: flex;
    align-items: flex-start;
    gap: var(--space-3);
    padding: var(--space-4);
    border: 1px solid color-mix(in srgb, var(--warning) 45%, var(--border));
    border-radius: var(--radius-l);
    background: color-mix(in srgb, var(--warning) 9%, var(--surface));
  }
  .warning > :global(svg) {
    flex: none;
    margin-top: 1px;
    color: var(--warning);
  }
  .warning div {
    flex: 1;
    min-width: 0;
  }
  .warning p {
    max-width: 78ch;
    margin: 2px 0 0;
    color: var(--muted);
  }

  .section-head {
    padding: var(--space-4) var(--space-4) var(--space-3);
    border-bottom: 1px solid var(--border);
  }
  h2 {
    margin: 0;
    font-size: 14px;
    font-weight: 600;
  }
  .section-head p {
    margin: 2px 0 0;
    color: var(--muted);
  }

  .row,
  .conflict {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 56px;
    padding: var(--space-2) var(--space-3) var(--space-2) var(--space-4);
  }
  .row,
  .conflict {
    border-bottom: 1px solid var(--border);
  }
  li:last-child {
    border-bottom: 0;
  }
  .conflict {
    flex-wrap: wrap;
    padding-right: var(--space-4);
  }
  .choices {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2);
  }
  .tile {
    display: grid;
    flex: none;
    place-items: center;
    width: 36px;
    height: 36px;
    border-radius: var(--radius);
    background: var(--accent-soft);
    color: var(--accent);
  }
  .tile.ok {
    background: color-mix(in srgb, var(--success) 12%, transparent);
    color: var(--success);
  }
  .tile.bad {
    background: color-mix(in srgb, var(--danger) 12%, transparent);
    color: var(--danger);
  }
  .tile.off {
    background: var(--surface-2);
    color: var(--muted);
  }
  .text {
    display: grid;
    flex: 1;
    min-width: 0;
    line-height: 1.35;
  }
  .conflict .text {
    min-width: 200px;
  }
  .name,
  .meta {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name {
    color: var(--text);
    font-weight: 550;
  }
  .name a,
  a.name {
    color: inherit;
    text-decoration: none;
  }
  .name a:hover,
  a.name:hover {
    text-decoration: underline;
  }
  .row .name {
    font-weight: 500;
  }
  .local {
    color: var(--muted);
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 12px;
    font-weight: 400;
  }
  .meta {
    color: var(--muted);
    font-size: 12px;
  }
  .skipped {
    color: var(--warning);
  }
  .meta.ok {
    color: var(--success);
  }
  .meta.bad {
    color: var(--danger);
  }
  .dot {
    display: inline-block;
    width: 7px;
    height: 7px;
    margin-right: 3px;
    border-radius: 50%;
    background: var(--border);
  }
  .dot.on {
    background: var(--success);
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
  .setup {
    max-width: 440px;
    margin: 0 auto;
    padding: 0 var(--space-4) var(--space-8);
  }

  .steps {
    display: grid;
    gap: var(--space-3);
    margin: 0;
    padding-left: var(--space-5);
  }
  .steps li {
    min-width: 0;
    padding-left: var(--space-1);
  }
  .code-form {
    padding-top: var(--space-4);
    border-top: 1px solid var(--border);
  }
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
  .label {
    font-weight: 550;
  }
  fieldset {
    margin: 0;
    padding: 0;
    border: 0;
  }
  legend {
    margin-bottom: var(--space-1);
    padding: 0;
  }
  .picks {
    display: grid;
    gap: var(--space-1);
  }
  .pick {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    min-height: 42px;
    padding: 0 var(--space-3);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    color: var(--muted);
    cursor: pointer;
    transition:
      background var(--transition),
      border-color var(--transition);
  }
  .pick.on {
    border-color: color-mix(in srgb, var(--accent) 45%, var(--border));
    background: var(--accent-soft);
    color: var(--text);
  }
  .pick.has {
    cursor: default;
    opacity: 0.75;
  }
  .pick input {
    width: 16px;
    height: 16px;
    margin: 0;
    accent-color: var(--accent);
  }
  .pick-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    color: var(--text);
    font-weight: 550;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .pick-note {
    color: var(--muted);
    font-size: 12px;
  }
  .tree {
    height: min(220px, 34dvh);
    padding: var(--space-1);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow-y: auto;
  }
  .note,
  .dialog-text {
    margin: 0;
    color: var(--muted);
  }
  .note {
    font-size: 12px;
  }
  code {
    font-family: ui-monospace, 'SF Mono', Menlo, Consolas, monospace;
    font-size: 12px;
  }

  .bone {
    border-radius: var(--radius-s);
    background: var(--surface-2);
    animation: pulse 1.2s ease-in-out infinite;
  }
  .bone.tile {
    width: 30px;
    height: 30px;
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
  @media (max-width: 767px) {
    .head,
    .warning {
      flex-direction: column;
    }
    .device,
    .folder-head {
      flex-wrap: wrap;
    }
    /* The name gets the first line to itself; the buttons go below it. */
    .device .text,
    .folder-head .text {
      flex-basis: calc(100% - 36px - var(--space-3));
    }
    .name {
      white-space: normal;
      overflow-wrap: anywhere;
    }
    .meta {
      white-space: normal;
    }
  }
</style>
