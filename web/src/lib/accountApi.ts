// Typed wrappers for what Settings shows: my sessions and my activity.
import { api } from './api';

export type Session = {
  id: string;
  createdAt: number; // unix seconds
  lastSeenAt: number;
  ip: string;
  userAgent: string;
  /** The session this browser is using. */
  current: boolean;
};

export type AuditEntry = {
  id: number;
  time: number; // unix seconds
  userId: number | null;
  /** Empty when nobody was signed in, or the account no longer exists. */
  username: string;
  ip: string;
  action: string;
  detail: Record<string, unknown>;
};
type AuditPage = { entries: AuditEntry[]; more: boolean };

export const listSessions = () => api<{ sessions: Session[] }>('GET', '/api/me/sessions');
export const revokeSession = (id: string) => api('DELETE', `/api/me/sessions/${id}`);
export const revokeOtherSessions = () => api<{ revoked: number }>('POST', '/api/me/sessions/revoke-others');

/** My own entries, or with `all` everybody's (administrators only). */
export function listAudit(all: boolean, before = 0): Promise<AuditPage> {
  const q = before ? `?before=${before}` : '';
  return api<AuditPage>('GET', (all ? '/api/admin/audit' : '/api/me/audit') + q);
}
