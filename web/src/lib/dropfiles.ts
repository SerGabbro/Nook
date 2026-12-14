// Turns a drop (or a file picker selection) into a flat list of files with
// their relative paths, walking dropped folders.

export type Picked = { file: File; rel: string };
export type Dropped = { files: Picked[]; emptyDirs: string[] };

function readAll(reader: FileSystemDirectoryReader): Promise<FileSystemEntry[]> {
  return new Promise((resolve, reject) => {
    const all: FileSystemEntry[] = [];
    // readEntries returns results in batches; keep asking until it is empty.
    const next = () =>
      reader.readEntries((batch) => {
        if (batch.length === 0) resolve(all);
        else {
          all.push(...batch);
          next();
        }
      }, reject);
    next();
  });
}

async function walk(entry: FileSystemEntry, prefix: string, out: Dropped): Promise<void> {
  const rel = prefix ? `${prefix}/${entry.name}` : entry.name;
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject));
    out.files.push({ file, rel });
    return;
  }
  const children = await readAll((entry as FileSystemDirectoryEntry).createReader());
  if (children.length === 0) out.emptyDirs.push(rel);
  for (const child of children) await walk(child, rel, out);
}

export async function fromDrop(data: DataTransfer): Promise<Dropped> {
  const out: Dropped = { files: [], emptyDirs: [] };
  // Entries must be taken synchronously: the DataTransfer is emptied once the event handler returns.
  const entries = Array.from(data.items)
    .filter((i) => i.kind === 'file')
    .map((i) => i.webkitGetAsEntry?.() ?? null);
  const plain = Array.from(data.files);
  if (entries.some((e) => e === null)) {
    for (const file of plain) out.files.push({ file, rel: file.name });
    return out;
  }
  for (const entry of entries) await walk(entry!, '', out);
  return out;
}

export function fromInput(input: HTMLInputElement): Picked[] {
  return Array.from(input.files ?? []).map((file) => ({ file, rel: file.webkitRelativePath || file.name }));
}

export function hasFiles(e: DragEvent): boolean {
  return Array.from(e.dataTransfer?.types ?? []).includes('Files');
}
