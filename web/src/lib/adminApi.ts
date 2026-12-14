// Typed wrappers for the administrator API.
import { api } from './api';
import type { Space } from './spacesApi';

// Spaces are changed through lib/spacesApi.ts (scope "admin").
export type { Space };
export type AdminUser = {
  id: number;
  username: string;
  isAdmin: boolean;
  disabled: boolean;
  /** Still on the temporary password an administrator gave them. */
  mustChangePassword: boolean;
  createdAt: number; // unix seconds
  quota: number | null;
  used: number;
  trashUsed: number;
  devices: number;
};
export type SystemInfo = {
  version: string;
  uptimeSeconds: number;
  memoryBytes: number;
  diskTotal: number;
  diskFree: number;
  diskAlmostFull: boolean;
  diskWarnAt: number; // percent
  rescan: { running: boolean; finishedAt: number; error: string };
};

export const listSpaces = () => api<{ spaces: Space[]; holdDays: number }>('GET', '/api/admin/spaces');
export const listUsers = () => api<{ users: AdminUser[]; holdDays: number }>('GET', '/api/admin/users');

/** The temporary password is in this answer and nowhere else, ever again. */
export const createUser = (username: string, isAdmin: boolean, quota: number | null) =>
  api<{ user: AdminUser; temporaryPassword: string }>('POST', '/api/admin/users', { username, isAdmin, quota });

export const updateUser = (id: number, isAdmin: boolean, disabled: boolean, quota: number | null) =>
  api<AdminUser>('PUT', `/api/admin/users/${id}`, { isAdmin, disabled, quota });

export const resetPassword = (id: number) => api<{ temporaryPassword: string }>('POST', `/api/admin/users/${id}/reset-password`);

export const deleteUser = (id: number, confirm: string) => api('DELETE', `/api/admin/users/${id}`, { confirm });

export const getSystem = () => api<SystemInfo>('GET', '/api/admin/system');
export const startRescan = () => api<{ started: boolean }>('POST', '/api/admin/rescan');
