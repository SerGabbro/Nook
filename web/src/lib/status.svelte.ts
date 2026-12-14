// Whether the server's disk is nearly full. Every user is told: their next
// upload is what would fail.
import { api } from './api';

export const serverStatus = $state({ diskAlmostFull: false });

export async function refreshStatus(): Promise<void> {
  try {
    serverStatus.diskAlmostFull = (await api<{ diskAlmostFull: boolean }>('GET', '/api/status')).diskAlmostFull;
  } catch {
    // Keep the last answer: a blip must not make the warning flicker.
  }
}
