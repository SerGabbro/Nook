// Typed wrappers for the Cloud API.
import { api } from './api';

export type Entry = { name: string; path: string; isDir: boolean; size: number; mtime: number };
export type Listing = { path: string; canWrite: boolean; entries: Entry[] };

function query(params: [string, string][]): string {
  const q = new URLSearchParams();
  for (const [k, v] of params) q.append(k, v);
  return q.toString();
}

export const listFiles = (vol: string, path: string) =>
  api<Listing>('GET', `/api/files?${query([['vol', vol], ['path', path]])}`);

export const makeFolder = (vol: string, path: string) => api<Entry>('POST', '/api/files/mkdir', { vol, path });

export const moveEntry = (vol: string, from: string, to: string) =>
  api<Entry>('POST', '/api/files/move', { vol, from, to });

export const deleteEntries = (vol: string, paths: string[]) =>
  api<{ deleted: number }>('POST', '/api/files/delete', { vol, paths });

export function downloadUrl(vol: string, path: string, inline = false): string {
  const params: [string, string][] = [['vol', vol], ['path', path]];
  if (inline) params.push(['inline', '1']);
  return `/api/files/download?${query(params)}`;
}

export function zipUrl(vol: string, paths: string[]): string {
  return `/api/files/zip?${query([['vol', vol], ...paths.map((p): [string, string] => ['paths', p])])}`;
}

/** "Docs/My file.txt" → "Docs/My%20file.txt" for use in the app's own URLs. */
export function encodePath(path: string): string {
  return path.split('/').map(encodeURIComponent).join('/');
}

export function joinPath(dir: string, name: string): string {
  return dir ? `${dir}/${name}` : name;
}

export function parentPath(path: string): string {
  const i = path.lastIndexOf('/');
  return i < 0 ? '' : path.slice(0, i);
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1);
}

// ── Trash ──────────────────────────────────────────────────────────────────

export type TrashItem = {
  id: string;
  name: string;
  originalPath: string;
  isDir: boolean;
  size: number;
  deletedAt: number; // unix seconds
  expiresAt: number;
  deletedBy: string;
  byDevice: boolean;
};
type TrashListing = { items: TrashItem[]; size: number; days: number; canWrite: boolean };

export const listTrash = (vol: string) => api<TrashListing>('GET', `/api/trash?${query([['vol', vol]])}`);
export const restoreTrash = (vol: string, ids: string[]) =>
  api<{ restored: string[] }>('POST', '/api/trash/restore', { vol, ids });
export const deleteTrash = (vol: string, ids: string[]) => api<{ deleted: number }>('POST', '/api/trash/delete', { vol, ids });
export const emptyTrash = (vol: string) => api<{ deleted: number }>('POST', '/api/trash/empty', { vol });

// ── Search ─────────────────────────────────────────────────────────────────

export type SearchResult = Entry & { vol: string; volName: string };

export const searchFiles = (q: string) =>
  api<{ results: SearchResult[]; truncated: boolean }>('GET', `/api/search?${query([['q', q]])}`);

/** The app URL of a volume's root: "/files" for my own, "/shared/<id>" for a space. */
export function volumeBase(vol: string): string {
  return vol === 'me' ? '/files' : `/shared/${vol}`;
}

export function folderUrl(vol: string, path: string): string {
  return path ? `${volumeBase(vol)}/${encodePath(path)}` : volumeBase(vol);
}
