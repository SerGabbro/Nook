// Display helpers shared by every page.

const UNITS = ['B', 'KB', 'MB', 'GB', 'TB'];

export function formatBytes(n: number): string {
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) {
    n /= 1024;
    i++;
  }
  const digits = i === 0 || n >= 100 ? 0 : 1;
  return `${n.toFixed(digits)} ${UNITS[i]}`;
}

const dateFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' });
const timeFmt = new Intl.DateTimeFormat(undefined, { timeStyle: 'short' });

/** "Today, 14:05" for today, otherwise the date. */
export function formatDate(ms: number): string {
  const d = new Date(ms);
  const now = new Date();
  if (d.toDateString() === now.toDateString()) return `Today, ${timeFmt.format(d)}`;
  return dateFmt.format(d);
}

export type FileKind = 'folder' | 'image' | 'video' | 'audio' | 'pdf' | 'sheet' | 'archive' | 'text' | 'file';

const KINDS: Record<string, FileKind> = {};
function kinds(kind: FileKind, exts: string): void {
  for (const e of exts.split(' ')) KINDS[e] = kind;
}
kinds('image', 'png jpg jpeg gif webp avif bmp ico svg heic tif tiff raw');
kinds('video', 'mp4 m4v webm mov ogv mkv avi');
kinds('audio', 'mp3 m4a aac ogg oga opus wav flac');
kinds('pdf', 'pdf');
kinds('sheet', 'xls xlsx ods csv tsv numbers');
kinds('archive', 'zip tar gz tgz bz2 xz 7z rar zst');
kinds('text', 'txt md log doc docx odt rtf pages json xml yml yaml html css js ts go py sh');

function ext(name: string): string {
  const i = name.lastIndexOf('.');
  return i > 0 ? name.slice(i + 1).toLowerCase() : '';
}

export function fileKind(name: string, isDir: boolean): FileKind {
  return isDir ? 'folder' : (KINDS[ext(name)] ?? 'file');
}

// Must match inlineTypes in internal/files/download.go: the server decides,
// this only chooses between "Open" and "Download" in the UI.
const INLINE = new Set(
  'png jpg jpeg gif webp avif bmp ico pdf txt md log csv mp3 m4a aac ogg oga opus wav flac mp4 m4v webm mov ogv'.split(' '),
);

export function canOpenInline(name: string): boolean {
  return INLINE.has(ext(name));
}

export function plural(n: number, one: string, many = one + 's'): string {
  return `${n} ${n === 1 ? one : many}`;
}

const dateTimeFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

/** Date and time, always both: for logs, where "today" is not enough. */
export function formatDateTime(ms: number): string {
  return dateTimeFmt.format(new Date(ms));
}

/** "3 days", "5 hours", "12 minutes": how long something has been going on. */
export function formatDuration(seconds: number): string {
  if (seconds >= 2 * 86400) return `${Math.floor(seconds / 86400)} days`;
  if (seconds >= 2 * 3600) return `${Math.floor(seconds / 3600)} hours`;
  if (seconds >= 120) return `${Math.floor(seconds / 60)} minutes`;
  return 'a moment';
}

/** "Firefox on Linux" from a User-Agent header; the raw text if nothing is recognised. */
export function describeBrowser(ua: string): string {
  const browser = /Firefox\//.test(ua) ? 'Firefox' : /Edg\//.test(ua) ? 'Edge' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : '';
  const os = /Android/.test(ua)
    ? 'Android'
    : /iPhone|iPad/.test(ua)
      ? 'iOS'
      : /Windows/.test(ua)
        ? 'Windows'
        : /Mac OS X/.test(ua)
          ? 'macOS'
          : /Linux/.test(ua)
            ? 'Linux'
            : '';
  if (browser && os) return `${browser} on ${os}`;
  return browser || os || ua || 'Unknown browser';
}
