// Shared spaces, from both sides: the Admin page (/api/admin/spaces: every
// space, quotas too) and a space's own members (/api/spaces: anyone can
// make one; its managers rename it, choose members and delete it).
import { api } from './api';

export type Role = 'manage' | 'edit' | 'view';
export type Member = { userId: number; username: string; canWrite: boolean; canManage: boolean };
export type Space = {
  id: number;
  name: string;
  quota: number | null;
  used: number;
  trashUsed: number;
  createdAt: number;
  members: Member[];
};
export type DirectoryUser = { id: number; username: string; disabled?: boolean };

export const roleOf = (m: { canWrite: boolean; canManage: boolean }): Role => (m.canManage ? 'manage' : m.canWrite ? 'edit' : 'view');
const flags = (role: Role) => ({ canWrite: role !== 'view', canManage: role === 'manage' });

export const ROLES: { value: Role; label: string }[] = [
  { value: 'manage', label: 'Manager' },
  { value: 'edit', label: 'Can edit' },
  { value: 'view', label: 'View only' },
];

/** Where the calls go: the Admin page, or a member's own view. */
export type Scope = 'admin' | 'member';
const base = (scope: Scope) => (scope === 'admin' ? '/api/admin/spaces' : '/api/spaces');

export const getSpace = (id: number | string) => api<Space>('GET', `/api/spaces/${id}`);
export const directory = () => api<{ users: DirectoryUser[] }>('GET', '/api/users');

export const createSpace = (scope: Scope, name: string, quota: number | null, members: { userId: number; role: Role }[]) =>
  api<Space>('POST', base(scope), { name, quota, members: members.map((m) => ({ userId: m.userId, ...flags(m.role) })) });

export const updateSpace = (scope: Scope, id: number, name: string, quota: number | null) =>
  api<Space>('PUT', `${base(scope)}/${id}`, { name, quota });

export const deleteSpace = (scope: Scope, id: number, confirm: string) => api('DELETE', `${base(scope)}/${id}`, { confirm });

export const setMember = (scope: Scope, id: number, userId: number, role: Role) =>
  api<Space>('PUT', `${base(scope)}/${id}/members/${userId}`, flags(role));

export const removeMember = (scope: Scope, id: number, userId: number) => api<Space | null>('DELETE', `${base(scope)}/${id}/members/${userId}`);
