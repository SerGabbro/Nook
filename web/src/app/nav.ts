import type { Component } from 'svelte';
import FolderIcon from '@lucide/svelte/icons/folder';
import RefreshIcon from '@lucide/svelte/icons/refresh-cw';
import SendIcon from '@lucide/svelte/icons/send';
import SettingsIcon from '@lucide/svelte/icons/settings';
import ShieldIcon from '@lucide/svelte/icons/shield';
import TrashIcon from '@lucide/svelte/icons/trash-2';

export type NavItem = {
  path: string;
  label: string;
  icon: Component<{ size?: number | string }>;
  /** Shown in the mobile tab bar. */
  primary: boolean;
  /**
   * The sidebar section. Transfers and Sync are deliberately apart from the
   * cloud: a link's files and a computer's folders are not "my files".
   */
  group: 'cloud' | 'sharing' | 'devices' | 'account';
  adminOnly?: boolean;
};

export const GROUP_LABELS: Record<NavItem['group'], string> = {
  cloud: 'Cloud',
  sharing: 'Sharing',
  devices: 'Devices',
  account: '',
};

export const NAV: NavItem[] = [
  { path: '/files', label: 'My files', icon: FolderIcon, primary: true, group: 'cloud' },
  { path: '/trash', label: 'Trash', icon: TrashIcon, primary: true, group: 'cloud' },
  { path: '/transfers', label: 'Transfers', icon: SendIcon, primary: true, group: 'sharing' },
  { path: '/sync', label: 'Sync', icon: RefreshIcon, primary: true, group: 'devices' },
  { path: '/admin', label: 'Admin', icon: ShieldIcon, primary: false, group: 'account', adminOnly: true },
  { path: '/settings', label: 'Settings', icon: SettingsIcon, primary: false, group: 'account' },
];

/** The mobile tab bar: same items, its own order and shorter names. */
export const TABS = ['/files', '/transfers', '/sync', '/trash'];
export const tabLabel = (item: NavItem) => (item.path === '/files' ? 'Files' : item.label);
