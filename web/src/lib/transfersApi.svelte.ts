// Typed wrappers for the transfer management API (signed-in users).
import { api } from './api';

export type Transfer = {
  id: string;
  kind: 'send' | 'receive';
  title: string;
  message: string;
  status: 'active' | 'expired' | 'revoked' | 'exhausted';
  /** Empty if the server can no longer show the link. */
  url: string;
  hasPassword: boolean;
  createdAt: number; // unix seconds
  expiresAt: number;
  /** Files on offer (send) or received so far (receive), and their size. */
  files: number;
  size: number;
  maxDownloads: number | null;
  downloadCount: number;
  /** Receive links: files wait in the Transfers inbox, apart from the cloud. */
  inbox: boolean;
  /** Older receive links (inbox false): the folder files land in. targetVol is empty if I can no longer write there. */
  targetVol?: string;
  targetName?: string;
  targetDir: string;
  maxBytes: number | null;
  maxFiles: number | null;
};
export type TransferFile = { id: string; name: string; size: number; uploader?: string; createdAt?: number };
type TransferNote = { uploader: string; note: string; createdAt: number };
export type TransferDetail = { transfer: Transfer; files: TransferFile[]; notes: TransferNote[] };

export const listTransfers = () => api<{ transfers: Transfer[]; maxDays: number }>('GET', '/api/transfers');
export const getTransfer = (id: string) => api<TransferDetail>('GET', `/api/transfers/${id}`);

type SendRequest = {
  title: string;
  message: string;
  expiresIn: number; // seconds
  password: string;
  maxDownloads: number | null;
  uploads: { uploadId: string; name: string }[];
  cloud: { vol: string; path: string }[];
};
export const createSend = (req: SendRequest) => api<Transfer>('POST', '/api/transfers/send', req);

type ReceiveRequest = {
  title: string;
  expiresIn: number;
  password: string;
  maxBytes: number;
  maxFiles: number;
};
export const createReceive = (req: ReceiveRequest) => api<Transfer>('POST', '/api/transfers/receive', req);

export const revokeTransfer = (id: string) => api<Transfer>('POST', `/api/transfers/${id}/revoke`);
export const extendTransfer = (id: string, expiresIn: number) => api<Transfer>('POST', `/api/transfers/${id}/extend`, { expiresIn });
/** Gone from the list, with every file it holds. */
export const deleteTransfer = (id: string) => api('DELETE', `/api/transfers/${id}`);

// The owner's side of stored files (an inbox's received files, a send link's copies).
export const transferFileUrl = (id: string, fileId: string) => `/api/transfers/${id}/files/${fileId}`;
export const transferZipUrl = (id: string) => `/api/transfers/${id}/zip`;
export const deleteTransferFile = (id: string, fileId: string) => api('DELETE', transferFileUrl(id, fileId));
/** Moves received files into a cloud folder (all of them when files is empty). */
export const saveToCloud = (id: string, vol: string, dir: string, files: string[] = []) =>
  api<{ saved: number; vol: string; dir: string }>('POST', `/api/transfers/${id}/save`, { vol, dir, files });

/** A folder name made from a title, as the server would accept it. */
export function folderName(title: string): string {
  // eslint-disable-next-line no-control-regex
  const clean = title.replace(/[/\\:*?"<>|\u0000-\u001f]/g, '_').trim().replace(/^\.+$/, '_');
  return clean.slice(0, 120) || 'Received';
}

/** The lifetimes offered in the UI, capped by the server's maximum. */
export function lifetimes(maxDays: number): { value: string; label: string }[] {
  return [
    { value: '3600', label: '1 hour' },
    { value: '86400', label: '1 day' },
    { value: '604800', label: '7 days' },
    { value: '2592000', label: '30 days' },
  ].filter((o) => Number(o.value) <= maxDays * 86400);
}

/** "in 6 days", "in 3 hours", "in a few minutes". */
export function timeLeft(expiresAt: number): string {
  const s = expiresAt - Date.now() / 1000;
  if (s >= 2 * 86400) return `in ${Math.round(s / 86400)} days`;
  if (s >= 2 * 3600) return `in ${Math.round(s / 3600)} hours`;
  if (s >= 120) return `in ${Math.round(s / 60)} minutes`;
  return 'in a moment';
}

// "Send as link" in the file browser hands its selection to the Transfers
// page through here.
export type CloudPick = { vol: string; path: string; name: string; isDir: boolean };
export const sendDraft = $state<{ cloud: CloudPick[] | null }>({ cloud: null });
