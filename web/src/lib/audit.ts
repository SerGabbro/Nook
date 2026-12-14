// Turns audit log entries (an action name and a bag of details) into
// sentences. An action this file does not know is shown by its name, so a
// new one on the server is never hidden.
import type { AuditEntry } from './accountApi';
import { formatBytes, plural } from './format';

function str(v: unknown): string {
  return typeof v === 'string' || typeof v === 'number' ? String(v) : '';
}

function quoted(v: unknown): string {
  return `“${str(v)}”`;
}

function userChanges(d: Record<string, unknown>): string {
  const parts: string[] = [];
  if ('admin' in d) parts.push(d.admin ? 'made administrator' : 'no longer administrator');
  if ('disabled' in d) parts.push(d.disabled ? 'disabled' : 'enabled');
  if ('quota' in d) parts.push(typeof d.quota === 'number' ? `storage limit ${formatBytes(d.quota)}` : 'no storage limit');
  return parts.join(', ');
}

const TEXT: Record<string, (d: Record<string, unknown>) => string> = {
  login: () => 'Signed in',
  login_failed: (d) =>
    `Failed sign-in${d.username ? ` as ${quoted(d.username)}` : ''}: ${d.reason === 'account_disabled' ? 'account disabled' : 'wrong username or password'}`,
  logout: () => 'Signed out',
  password_change: () => 'Changed password',
  password_change_failed: () => 'Tried to change the password with a wrong current password',
  password_reset: (d) => `Reset the password of ${str(d.username)}${d.via === 'cli' ? ' from the server console' : ''}`,
  session_revoke: () => 'Signed out one session',
  session_revoke_others: (d) => `Signed out everywhere else (${plural(Number(d.count) || 0, 'session')})`,
  user_create: (d) => `Created ${d.admin ? 'administrator' : 'user'} ${str(d.username)}${d.via === 'cli' ? ' from the server console' : ''}`,
  user_update: (d) => `Changed user ${str(d.username)}: ${userChanges(d)}`,
  user_delete: (d) => `Deleted user ${str(d.username)}`,
  space_create: (d) => `Created shared space ${quoted(d.name)}`,
  space_update: (d) => `Changed shared space ${quoted(d.name)}`,
  space_delete: (d) => `Deleted shared space ${quoted(d.name)}`,
  space_member_set: (d) =>
    `Gave ${str(d.username)} ${d.canManage ? 'manager' : d.canWrite ? 'edit' : 'view-only'} access to ${quoted(d.name)}`,
  space_member_remove: (d) => `Removed ${str(d.username)} from ${quoted(d.name)}`,
  rescan: () => 'Started a storage rescan',
  device_enroll: (d) => `Connected device ${quoted(d.name)}`,
  device_approve: (d) => `Approved device ${quoted(d.name)}`,
  device_revoke: (d) => `Disconnected device ${quoted(d.name)}`,
  folder_add: (d) => `Started syncing ${d.path ? quoted(d.path) : 'all files'} to ${quoted(d.name)} as ${quoted(d.localDir)}`,
  folder_pause: (d) => `Paused syncing ${quoted(d.localDir)}${d.reason === 'safety_brake' ? ' (safety brake: too many deletions at once)' : ''}`,
  folder_resume: (d) => `Resumed syncing ${quoted(d.localDir)}`,
  folder_remove: (d) => `Stopped syncing ${quoted(d.localDir)}`,
  conflict_resolve: (d) => `Resolved a sync conflict on ${quoted(d.path)}`,
  transfer_create: (d) => (d.kind === 'receive' ? 'Created a link to receive files' : `Created a link to send ${plural(Number(d.files) || 0, 'file')}`),
  transfer_revoke: () => 'Revoked a transfer link',
  transfer_extend: () => 'Changed the expiry of a transfer link',
  transfer_download: (d) => (d.file === '*' ? 'Someone downloaded all files of a link' : `Someone downloaded ${quoted(d.file)} from a link`),
  transfer_saved: (d) => `Saved ${plural(Number(d.files) || 0, 'received file')} into ${d.dir ? quoted(d.dir) : 'a folder'}`,
  transfer_delete: () => 'Deleted a transfer',
  transfer_file_delete: (d) => `Deleted ${quoted(d.file)} from a transfer inbox`,
  transfer_received: (d) => `Received ${quoted(d.path)} through a link${d.uploader ? ` from ${quoted(d.uploader)}` : ''}`,
};

export function describe(e: AuditEntry): string {
  const text = TEXT[e.action];
  return text ? text(e.detail ?? {}) : e.action.replaceAll('_', ' ');
}

/** Entries that deserve a second look in a long list. */
export function isWarning(e: AuditEntry): boolean {
  return e.action === 'login_failed' || e.action === 'password_change_failed';
}
