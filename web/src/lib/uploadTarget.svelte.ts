// Where new uploads go: the folder currently shown by the file browser.
// The top-bar Upload button and the file browser share it.
import { enqueueUploads } from './uploads.svelte';
import { joinPath, makeFolder } from './filesApi';
import type { Dropped, Picked } from './dropfiles';

export const uploadTarget = $state({ vol: 'me', dir: '', canWrite: true });

let picker: HTMLInputElement | null = null;

/** The hidden <input type="file"> rendered once by the shell. */
export function registerPicker(el: HTMLInputElement): void {
  picker = el;
}

export function openPicker(): void {
  picker?.click();
}

export function uploadPicked(files: Picked[], emptyDirs: Dropped['emptyDirs'] = []): void {
  const { vol, dir } = uploadTarget;
  enqueueUploads(
    vol,
    files.map(({ file, rel }) => ({ file, path: joinPath(dir, rel) })),
  );
  // Folders with nothing in them have no upload to create them.
  for (const d of emptyDirs) makeFolder(vol, joinPath(dir, d)).catch(() => {});
}
