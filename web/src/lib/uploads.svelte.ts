// The upload queue: resumable, chunked uploads that survive dropped
// connections. One protocol for everything:
//   POST /api/uploads → PUT chunks at explicit offsets → POST commit.
import { api, ApiError } from './api';
import { cancelHandle, discardUpload, newHandle, sendFile, type UploadHandle } from './chunked';
import { baseName } from './filesApi';
import { refreshVolumes } from './volumes.svelte';

export type UploadItem = {
  id: number;
  vol: string;
  /** Full destination path inside the volume. */
  path: string;
  name: string;
  size: number;
  sent: number;
  status: 'queued' | 'uploading' | 'done' | 'error' | 'conflict' | 'canceled';
  error: string;
};

export const uploads = $state<{ items: UploadItem[]; /** Bumps whenever a file lands, so open folders can refresh. */ landed: number }>({
  items: [],
  landed: 0,
});

// Things that must not be made reactive live beside the state, keyed by item ID.
type Work = { file: File; handle: UploadHandle };
const work = new Map<number, Work>();

const BASE = '/api/uploads';
const CONCURRENCY = 2;
let nextId = 1;
let running = 0;

export function enqueueUploads(vol: string, files: { file: File; path: string }[]): void {
  for (const { file, path } of files) {
    const id = nextId++;
    work.set(id, { file, handle: newHandle() });
    uploads.items.push({ id, vol, path, name: baseName(path), size: file.size, sent: 0, status: 'queued', error: '' });
  }
  pump();
}

function pump(): void {
  while (running < CONCURRENCY) {
    const item = uploads.items.find((i) => i.status === 'queued');
    if (!item) return;
    item.status = 'uploading';
    running++;
    run(item).finally(() => {
      running--;
      pump();
    });
  }
}

async function run(item: UploadItem): Promise<void> {
  const w = work.get(item.id)!;
  try {
    const id = await sendFile(BASE, w.file, { vol: item.vol, path: item.path }, w.handle, (sent) => (item.sent = sent));
    if (id === null || isCanceled(item)) return;
    await commit(item, false);
  } catch (e) {
    if (isCanceled(item)) return;
    fail(item, e);
  }
}

// status changes from other code paths (cancel) while run() is awaiting.
function isCanceled(item: UploadItem): boolean {
  return (item.status as string) === 'canceled';
}

function fail(item: UploadItem, e: unknown): void {
  if (e instanceof ApiError && e.code === 'exists') {
    item.status = 'conflict';
    item.error = 'A file with this name already exists.';
    return;
  }
  item.status = 'error';
  item.error = e instanceof ApiError ? e.message : 'Upload failed.';
  discard(item);
}

async function commit(item: UploadItem, overwrite: boolean): Promise<void> {
  const w = work.get(item.id)!;
  await api('POST', '/api/files/commit', {
    uploadId: w.handle.uploadId,
    vol: item.vol,
    path: item.path,
    overwrite,
    mtime: w.file.lastModified,
  });
  item.sent = item.size;
  item.status = 'done';
  work.delete(item.id);
  uploads.landed++;
  refreshVolumes();
}

/** Frees the server-side session of an upload that will not be finished. */
function discard(item: UploadItem): void {
  const w = work.get(item.id);
  if (w) discardUpload(BASE, w.handle);
  work.delete(item.id);
}

export function cancelUpload(item: UploadItem): void {
  if (item.status === 'done' || item.status === 'canceled') return;
  const w = work.get(item.id);
  item.status = 'canceled';
  if (w) cancelHandle(BASE, w.handle);
  work.delete(item.id);
}

/** Conflict resolution: replace the existing file with the uploaded one. */
export async function replaceExisting(item: UploadItem): Promise<void> {
  if (item.status !== 'conflict') return;
  item.status = 'uploading';
  item.error = '';
  try {
    await commit(item, true);
  } catch (e) {
    fail(item, e);
  }
}

/** Removes finished, failed and canceled items from the list. */
export function clearFinished(): void {
  uploads.items = uploads.items.filter((i) => i.status === 'queued' || i.status === 'uploading' || i.status === 'conflict');
}

export function activeUploads(): number {
  return uploads.items.filter((i) => i.status === 'queued' || i.status === 'uploading').length;
}

// Warn before closing the tab while files are still on their way.
window.addEventListener('beforeunload', (e) => {
  if (activeUploads() > 0) e.preventDefault();
});
