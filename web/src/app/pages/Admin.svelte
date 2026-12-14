<script lang="ts">
  import BoxesIcon from '@lucide/svelte/icons/boxes';
  import HistoryIcon from '@lucide/svelte/icons/history';
  import LayoutIcon from '@lucide/svelte/icons/layout-dashboard';
  import ServerIcon from '@lucide/svelte/icons/server';
  import ShieldIcon from '@lucide/svelte/icons/shield';
  import UsersIcon from '@lucide/svelte/icons/users';
  import SideNav from '../../lib/components/SideNav.svelte';
  import { router } from '../../lib/router.svelte';
  import AuditList from '../AuditList.svelte';
  import AdminOverview from './AdminOverview.svelte';
  import AdminSpaces from './AdminSpaces.svelte';
  import AdminSystem from './AdminSystem.svelte';
  import AdminUsers from './AdminUsers.svelte';

  // Administration: accounts, shared spaces, everybody's activity and the
  // server itself. Administrators manage people and spaces here; none of it
  // opens anyone's files. Each section has its own address.
  const SECTIONS = [
    { href: '/admin', label: 'Overview', icon: LayoutIcon, sub: 'The state of the server at a glance, and what needs your attention.' },
    { href: '/admin/users', label: 'Users', icon: UsersIcon, sub: 'Everyone with an account. You see how much each person stores, never what.' },
    {
      href: '/admin/spaces',
      label: 'Shared spaces',
      icon: BoxesIcon,
      sub: 'Every shared space on the server, whoever made it. You manage them here but only see the files of those you belong to.',
    },
    {
      href: '/admin/activity',
      label: 'Activity',
      icon: HistoryIcon,
      sub: 'Everything recorded on this server, newest first: sign-ins, changes to accounts and spaces, devices and links.',
    },
    { href: '/admin/system', label: 'System', icon: ServerIcon, sub: 'Disk, memory and maintenance.' },
  ];
  const current = $derived(SECTIONS.find((s) => s.href === router.path));
</script>

<div class="admin">
  <header class="admin-head">
    <span class="eyebrow"><ShieldIcon size={13} />Administration</span>
    <h1>{current?.label ?? 'Admin'}</h1>
    <p class="sub">{current?.sub ?? 'This address does not lead anywhere. Pick a section.'}</p>
  </header>

  <div class="layout">
    <SideNav label="Admin sections" items={SECTIONS} current={current?.href} />

    <div class="pane">
      {#if router.path === '/admin'}
        <AdminOverview />
      {:else if router.path === '/admin/users'}
        <AdminUsers />
      {:else if router.path === '/admin/spaces'}
        <AdminSpaces />
      {:else if router.path === '/admin/activity'}
        <AuditList all />
      {:else if router.path === '/admin/system'}
        <AdminSystem />
      {/if}
    </div>
  </div>
</div>

<style>
  .admin {
    display: grid;
    gap: var(--space-6);
    min-width: 0;
  }
  .admin-head {
    display: grid;
    gap: var(--space-1);
  }
  .eyebrow {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    justify-self: start;
    padding: 2px var(--space-2);
    border-radius: 999px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 12px;
    font-weight: 600;
  }
  h1 {
    margin: var(--space-1) 0 0;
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
  }
  @media (max-width: 1023px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
      gap: var(--space-4);
    }
  }
</style>
