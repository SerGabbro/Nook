// One file over the resumable protocol: POST <base> creates a
// session, PUT <base>/<id> appends chunks at explicit offsets, HEAD says
// where to resume after a dropped connection. What happens to the finished
// upload is up to the caller (commit to a folder, add to a transfer, …).
//
// `base` is "/api/uploads" for signed-in users, or a receive link's own
// "/api/public/r/<token>/uploads".
import { api, ApiError } from './api';

/** The parts of one upload that cancel() needs to reach. Not reactive. */
export type UploadHandle = {
  uploadId: string | null;
  xhr: XMLHttpRequest | null;
  canceled: boolean;
};

export const newHandle = (): UploadHandle => ({
  uploadId: null,
  xhr: null,
  canceled: false,
});

const MAX_RETRIES = 8;
/** Bytes in memory, ready to send. */
type Bytes = Uint8Array<ArrayBuffer>;
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/**
 * Sends the whole file and resolves with the upload ID, or with null if the
 * handle was canceled meanwhile. `create` is the body of the creating POST
 * (it always carries the size).
 */
export async function sendFile(
  base: string,
  file: File,
  create: Record<string, unknown>,
  handle: UploadHandle,
  onProgress: (sent: number) => void,
): Promise<string | null> {
  const created = await api<{ id: string; chunkSize: number }>('POST', base, { ...create, size: file.size });
  handle.uploadId = created.id;
  if (handle.canceled) {
    discardUpload(base, handle);
    return null;
  }
  const chunkSize = Math.min(created.chunkSize, MAX_CLIENT_CHUNK);
  const reader = new ChunkReader(file);
  let offset = 0;
  let failures = 0;
  let readFailures = 0;
  try {
    while (offset < file.size) {
      if (handle.canceled) return null;
      try {
        const chunk = await reader.read(offset, chunkSize);
        if (handle.canceled) return null;
        offset = await putChunk(base, handle, offset, chunk, onProgress);
        failures = 0;
        readFailures = 0;
      } catch (e) {
        if (handle.canceled) return null;
        if (e instanceof ApiError && e.code === 'unreadable') {
          // The device would not hand over the file's bytes: try once more from a fresh read.
          if (++readFailures > MAX_READ_RETRIES) throw e;
          reader.reset();
          continue;
        }
        const transient = e instanceof ApiError && (e.status === 0 || e.status >= 500);
        if (!transient || ++failures > MAX_RETRIES) throw e;
        // The connection dropped: wait, ask the server how far it got, resume there.
        await sleep(Math.min(30_000, 500 * 2 ** failures));
        offset = await currentOffset(base, created.id);
      }
      onProgress(offset);
    }
  } finally {
    reader.reset();
  }
  return handle.canceled ? null : created.id;
}

/**
 * Chunks are at most this big whatever the server allows. iPhones and iPads
 * (Safari, and every iOS browser since they are all WebKit) stalled for good
 * after an 8 MiB first chunk of a photo, with no error; 5 MB photos in one
 * chunk went through.
 */
const MAX_CLIENT_CHUNK = 4 << 20;
/** How long reading one chunk from the device may take before it counts as stuck. */
const READ_TIMEOUT_MS = 30_000;
const MAX_READ_RETRIES = 2;

/**
 * Reads the file front to back through one stream instead of slicing it at
 * arbitrary offsets: on iOS, reading a picked photo past its first slice
 * could hang forever. Only the bytes not yet sent are kept in memory, so a
 * resume inside the current chunk needs no new read; a resume further back
 * (rare) restarts the stream.
 */
class ChunkReader {
  private stream: ReadableStreamDefaultReader<Bytes> | null = null;
  /** File position of buf[0]. */
  private pos = 0;
  private buf: Bytes = new Uint8Array(0);

  constructor(private file: File) {}

  /** Bytes [offset, offset+length) of the file, cut short at its end. */
  async read(offset: number, length: number): Promise<Bytes> {
    const end = Math.min(offset + length, this.file.size);
    if (offset < this.pos) this.reset();
    if (!this.stream) {
      this.stream = this.file.stream().getReader();
      this.pos = 0;
      this.buf = new Uint8Array(0);
    }
    const parts = [this.buf];
    let have = this.pos + this.buf.length;
    while (have < end) {
      const { done, value } = await withTimeout(this.stream.read(), READ_TIMEOUT_MS);
      if (done) throw unreadable(); // shorter than announced: the file changed or went away
      parts.push(value);
      have += value.length;
    }
    if (parts.length > 1) this.buf = join(parts, have - this.pos);
    // Forget what came before offset: the server has it.
    this.buf = this.buf.subarray(offset - this.pos);
    this.pos = offset;
    return this.buf.slice(0, end - offset);
  }

  reset(): void {
    this.stream?.cancel().catch(() => {});
    this.stream = null;
    this.pos = 0;
    this.buf = new Uint8Array(0);
  }
}

function join(parts: Bytes[], total: number): Bytes {
  const out = new Uint8Array(total);
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}

const unreadable = () => new ApiError(0, 'unreadable', 'Cannot read the file on this device. Please choose it again.');

async function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  let timer = 0;
  try {
    return await Promise.race([
      p.catch(() => {
        throw unreadable();
      }),
      new Promise<never>((_, reject) => {
        timer = window.setTimeout(() => reject(unreadable()), ms);
      }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

/** A chunk that makes no progress for this long is aborted and retried. */
const STALL_MS = 60_000;

/** PUTs one chunk (already in memory); resolves with the server's new offset. XHR because fetch cannot report upload progress. */
function putChunk(base: string, handle: UploadHandle, offset: number, data: Bytes, onProgress: (sent: number) => void): Promise<number> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    handle.xhr = xhr;
    // Watchdog: a request that stops moving is aborted, and sendFile resumes it.
    let stalled = false;
    let timer = 0;
    const arm = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => {
        stalled = true;
        xhr.abort();
      }, STALL_MS);
    };
    const done = () => clearTimeout(timer);
    xhr.open('PUT', `${base}/${handle.uploadId}`);
    xhr.setRequestHeader('Upload-Offset', String(offset));
    xhr.responseType = 'json';
    xhr.upload.onprogress = (e) => {
      arm();
      onProgress(offset + e.loaded);
    };
    xhr.onload = () => {
      done();
      const body = xhr.response as {
        offset?: number;
        error?: { code?: string; message?: string };
      } | null;
      // 409 wrong_offset carries the real position: continue from there.
      if ((xhr.status === 200 || xhr.status === 409) && typeof body?.offset === 'number') resolve(body.offset);
      else reject(new ApiError(xhr.status, body?.error?.code ?? 'error', body?.error?.message ?? 'Upload failed.'));
    };
    xhr.onerror = () => {
      done();
      reject(new ApiError(0, 'network', 'Connection lost.'));
    };
    xhr.onabort = () => {
      done();
      reject(stalled ? new ApiError(0, 'stalled', 'The upload stopped moving.') : new ApiError(0, 'aborted', 'Canceled.'));
    };
    arm();
    xhr.send(data);
  });
}

async function currentOffset(base: string, uploadId: string): Promise<number> {
  for (let attempt = 0; ; attempt++) {
    try {
      const res = await fetch(`${base}/${uploadId}`, {
        method: 'HEAD',
        credentials: 'same-origin',
      });
      if (res.status === 404) throw new ApiError(404, 'not_found', 'The upload expired. Please try again.');
      const offset = Number(res.headers.get('Upload-Offset'));
      if (res.ok && Number.isFinite(offset)) return offset;
    } catch (e) {
      if (e instanceof ApiError) throw e;
    }
    if (attempt >= MAX_RETRIES) throw new ApiError(0, 'network', 'Cannot reach the server.');
    await sleep(Math.min(30_000, 500 * 2 ** attempt));
  }
}

/** Frees the server-side session of an upload that will not be used. */
export function discardUpload(base: string, handle: UploadHandle): void {
  if (handle.uploadId) api('DELETE', `${base}/${handle.uploadId}`).catch(() => {});
  handle.uploadId = null;
}

/** Stops an upload in flight and frees its session. */
export function cancelHandle(base: string, handle: UploadHandle): void {
  handle.canceled = true;
  handle.xhr?.abort();
  discardUpload(base, handle);
}
