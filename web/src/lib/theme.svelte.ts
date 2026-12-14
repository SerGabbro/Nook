// Theme state. theme.js has already applied the stored choice before first
// paint; this module keeps it in sync afterwards.
import { api } from './api';

export type ThemeChoice = 'system' | 'light' | 'dark';

const STORAGE_KEY = 'nook-theme'; // keep in sync with theme.js
const systemDark = matchMedia('(prefers-color-scheme: dark)');

function stored(): ThemeChoice {
  try {
    const v = localStorage.getItem(STORAGE_KEY);
    if (v === 'light' || v === 'dark') return v;
  } catch {
    // Storage unavailable: behave as "system".
  }
  return 'system';
}

function resolve(choice: ThemeChoice): 'light' | 'dark' {
  return choice === 'system' ? (systemDark.matches ? 'dark' : 'light') : choice;
}

export const theme = $state({ choice: stored(), resolved: resolve(stored()) });

function apply(choice: ThemeChoice): void {
  theme.choice = choice;
  theme.resolved = resolve(choice);
  document.documentElement.dataset.theme = theme.resolved;
  try {
    localStorage.setItem(STORAGE_KEY, choice);
  } catch {
    // Not persisted locally; the server copy still is.
  }
}

systemDark.addEventListener('change', () => {
  if (theme.choice === 'system') apply('system');
});

/** Adopts the theme saved in the user's account (after login). */
export function adoptTheme(choice: ThemeChoice): void {
  if (choice !== theme.choice) apply(choice);
}

/** Changes the theme and saves it to the account. */
export function setTheme(choice: ThemeChoice): void {
  apply(choice);
  // Best effort: the local choice already applies if this fails.
  api('PUT', '/api/me/theme', { theme: choice }).catch(() => {});
}

export function toggleTheme(): void {
  setTheme(theme.resolved === 'dark' ? 'light' : 'dark');
}
