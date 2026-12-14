// Who is signed in. The cookie itself is HttpOnly; this only mirrors what
// the server says about it.
import { api, ApiError, setUnauthenticatedHandler } from './api';
import { adoptTheme, type ThemeChoice } from './theme.svelte';

export type User = {
  id: number;
  username: string;
  isAdmin: boolean;
  mustChangePassword: boolean;
  theme: ThemeChoice;
};

type Me = { user: User; notice?: string };

export const session = $state<{
  status: 'loading' | 'anonymous' | 'ready' | 'unreachable';
  user: User | null;
  /** One-time message from the server, e.g. after an admin password reset. */
  notice: string;
}>({ status: 'loading', user: null, notice: '' });

function signedIn(me: Me): void {
  session.user = me.user;
  session.status = 'ready';
  if (me.notice) session.notice = me.notice;
  adoptTheme(me.user.theme);
}

function signedOut(): void {
  session.user = null;
  session.status = 'anonymous';
}

setUnauthenticatedHandler(signedOut);

export async function loadSession(): Promise<void> {
  try {
    signedIn(await api<Me>('GET', '/api/me'));
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) signedOut();
    else session.status = 'unreachable';
  }
}

export async function login(username: string, password: string): Promise<void> {
  signedIn(await api<Me>('POST', '/api/auth/login', { username, password }));
}

export async function logout(): Promise<void> {
  try {
    await api('POST', '/api/auth/logout');
  } finally {
    session.notice = '';
    signedOut();
  }
}

export async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
  signedIn(await api<Me>('POST', '/api/me/password', { currentPassword, newPassword }));
}
