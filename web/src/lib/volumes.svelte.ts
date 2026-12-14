// The volumes I can open: my own files first, then the shared spaces I am a
// member of. The sidebar, the storage card and the trash read from here.
import { api } from './api';

export type Volume = {
  /** "me" or the space ID. */
  id: string;
  name: string;
  kind: 'user' | 'space';
  canWrite: boolean;
  /** Shared spaces: I may rename it, choose its members, delete it. */
  canManage: boolean;
  used: number;
  trashUsed: number;
  quota: number | null;
};

export const volumes = $state<{ list: Volume[]; loaded: boolean }>({ list: [], loaded: false });

/** Also the way to refresh the storage figures after files change. */
export async function refreshVolumes(): Promise<void> {
  try {
    volumes.list = (await api<{ volumes: Volume[] }>('GET', '/api/volumes')).volumes;
    volumes.loaded = true;
  } catch {
    // Keep the last known list: a blip must not empty the sidebar.
  }
}

export function findVolume(id: string): Volume | undefined {
  return volumes.list.find((v) => v.id === id);
}
