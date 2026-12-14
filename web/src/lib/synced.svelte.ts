// Which folders are kept in sync with a computer, so the file browser can
// mark them. Read from the Sync page's own API; refreshed when the app
// starts, when the Sync page loads, and when the window regains focus.
import { listDevices, type Device } from './syncApi';

/** "<vol>\n<path>" → names of the devices that sync that folder. */
export const synced = $state<{ map: Record<string, string[]> }>({ map: {} });

const key = (vol: string, path: string) => `${vol}\n${path}`;

export function setSynced(devices: Device[]): void {
  const map: Record<string, string[]> = {};
  for (const d of devices) {
    for (const f of d.folders) {
      if (!f.available) continue;
      const list = (map[key(f.vol, f.remotePath)] ??= []);
      if (!list.includes(d.name)) list.push(d.name);
    }
  }
  synced.map = map;
}

export async function refreshSynced(): Promise<void> {
  try {
    setSynced((await listDevices()).devices);
  } catch {
    // Keep what we had: the marks are a convenience.
  }
}

/** The devices syncing exactly this folder, or undefined. */
export function syncedWith(vol: string, path: string): string[] | undefined {
  return synced.map[key(vol, path)];
}

/** The nearest synced folder at or above path, if any. */
export function syncedAncestor(vol: string, path: string): { path: string; devices: string[] } | null {
  let p = path;
  for (;;) {
    const devices = synced.map[key(vol, p)];
    if (devices) return { path: p, devices };
    if (p === '') return null;
    const i = p.lastIndexOf('/');
    p = i < 0 ? '' : p.slice(0, i);
  }
}
