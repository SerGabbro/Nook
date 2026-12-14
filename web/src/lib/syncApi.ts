// Typed wrappers for the Sync page API (signed-in users). The daemon's own
// protocol (/api/sync/v1/) is not spoken from the browser.
import { api } from './api';

type FolderStatus = {
  state: 'idle' | 'syncing' | 'error' | 'paused';
  pending: number;
  lastError: string;
  lastSeq: number;
  /** Names that cannot be synced (not valid on every system). */
  skipped: string[] | null;
};
export type SyncFolder = {
  id: number;
  /** "me" or a space ID. */
  vol: string;
  volName: string;
  /** False when I can no longer change the volume: the folder cannot sync. */
  available: boolean;
  remotePath: string;
  localDir: string;
  paused: boolean;
  pausedReason: '' | 'user' | 'safety_brake' | 'access_removed';
  lastSyncAt: number | null; // unix seconds
  status: FolderStatus | null;
};
export type Device = {
  id: number;
  name: string;
  platform: string;
  version: string;
  createdAt: number;
  lastSeenAt: number | null;
  online: boolean;
  folders: SyncFolder[];
};
export type Conflict = {
  id: number;
  vol: string;
  volName: string;
  path: string;
  conflictPath: string;
  device: string;
  createdAt: number;
};
export type Enrollment = { code: string; name: string; platform: string; version: string; expiresAt: number };

export const listDevices = () => api<{ devices: Device[]; serverUrl: string }>('GET', '/api/sync/devices');
export const renameDevice = (id: number, name: string) => api('PUT', `/api/sync/devices/${id}`, { name });
export const revokeDevice = (id: number) => api('DELETE', `/api/sync/devices/${id}`);

export const addFolder = (deviceId: number, vol: string, path: string, localDir: string) =>
  api<{ id: number }>('POST', `/api/sync/devices/${deviceId}/folders`, { vol, path, localDir });
export const pauseFolder = (id: number) => api('POST', `/api/sync/folders/${id}/pause`);
export const resumeFolder = (id: number) => api('POST', `/api/sync/folders/${id}/resume`);
export const removeFolder = (id: number) => api('DELETE', `/api/sync/folders/${id}`);

export const listConflicts = () => api<{ conflicts: Conflict[] }>('GET', '/api/sync/conflicts');
export const resolveConflict = (id: number, keep: 'server' | 'device' | 'both') =>
  api('POST', `/api/sync/conflicts/${id}/resolve`, { keep });

const codePath = (code: string) => `/api/sync/enrollments/${encodeURIComponent(code)}`;
export const getEnrollment = (code: string) => api<Enrollment>('GET', codePath(code));
export const approveEnrollment = (code: string) => api('POST', `${codePath(code)}/approve`);
export const cancelEnrollment = (code: string) => api('DELETE', codePath(code));

/** "just now", "5 minutes ago", "3 hours ago", "2 days ago". */
export function ago(unixSeconds: number): string {
  const s = Math.max(0, Date.now() / 1000 - unixSeconds);
  if (s < 90) return 'just now';
  if (s < 90 * 60) return `${Math.round(s / 60)} minutes ago`;
  if (s < 36 * 3600) return `${Math.round(s / 3600)} hours ago`;
  return `${Math.round(s / 86400)} days ago`;
}

/** Where a synced folder lives on the device, as its user would write it. */
export function localPath(platform: string, localDir: string): string {
  return platform === 'windows' ? `%USERPROFILE%\\Nook\\${localDir}` : `~/Nook/${localDir}`;
}
