<script lang="ts">
  import ArchiveIcon from '@lucide/svelte/icons/archive';
  import FileIconPlain from '@lucide/svelte/icons/file';
  import TextIcon from '@lucide/svelte/icons/file-text';
  import FilmIcon from '@lucide/svelte/icons/film';
  import FolderIcon from '@lucide/svelte/icons/folder';
  import ImageIcon from '@lucide/svelte/icons/image';
  import MusicIcon from '@lucide/svelte/icons/music';
  import SheetIcon from '@lucide/svelte/icons/table';
  import SyncIcon from '@lucide/svelte/icons/refresh-cw';
  import { fileKind, type FileKind } from '../format';

  // synced: the folder is kept in sync with a computer (a small badge).
  let { name, isDir, synced = false }: { name: string; isDir: boolean; synced?: boolean } = $props();

  const ICONS: Record<FileKind, typeof FolderIcon> = {
    folder: FolderIcon,
    image: ImageIcon,
    video: FilmIcon,
    audio: MusicIcon,
    pdf: TextIcon,
    sheet: SheetIcon,
    archive: ArchiveIcon,
    text: TextIcon,
    file: FileIconPlain,
  };
  const kind = $derived(fileKind(name, isDir));
  const Icon = $derived(ICONS[kind]);
</script>

<span class="tile {kind}" aria-hidden="true">
  <Icon size={16} />
  {#if synced}<span class="badge"><SyncIcon size={9} strokeWidth={3} /></span>{/if}
</span>

<style>
  /* Rounded tile: icon in the type colour on a 12% tint of it. */
  .tile {
    --c: var(--muted);
    position: relative;
    display: inline-grid;
    place-items: center;
    flex: none;
    width: 30px;
    height: 30px;
    border-radius: var(--radius-s);
    background: color-mix(in srgb, var(--c) 12%, transparent);
    color: var(--c);
  }
  .badge {
    position: absolute;
    right: -4px;
    bottom: -4px;
    display: grid;
    place-items: center;
    width: 15px;
    height: 15px;
    border: 2px solid var(--surface);
    border-radius: 50%;
    background: var(--success);
    color: #fff;
  }
  .folder {
    --c: var(--type-folder);
  }
  .image {
    --c: var(--type-image);
  }
  .video,
  .audio {
    --c: var(--type-video);
  }
  .pdf {
    --c: var(--type-pdf);
  }
  .sheet {
    --c: var(--type-sheet);
  }
  .archive {
    --c: var(--type-archive);
  }
  .text {
    --c: var(--type-text);
  }
</style>
