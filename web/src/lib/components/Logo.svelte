<script lang="ts">
  // The Nook mark, inline so it needs no request and scales crisply. Same
  // drawing as lib/assets/nook.svg (the favicon); gradient IDs are made
  // unique per instance because SVG IDs are global to the page.
  let { size = 28 }: { size?: number } = $props();
  const id = $props.id();
</script>

<svg class="logo" width={size} height={size} viewBox="0 0 1024 1024" aria-hidden="true" focusable="false">
  <defs>
    <radialGradient id="{id}-bg" cx="0.3" cy="0.2" r="1">
      <stop offset="0" stop-color="#1b2a66" />
      <stop offset="0.55" stop-color="#0b1130" />
      <stop offset="1" stop-color="#070a1c" />
    </radialGradient>
    <linearGradient id="{id}-l" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="#8fb8ff" />
      <stop offset="1" stop-color="#1c86ff" />
    </linearGradient>
    <linearGradient id="{id}-r" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="#3f95ff" />
      <stop offset="1" stop-color="#0b4dff" />
    </linearGradient>
    <linearGradient id="{id}-d" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0" stop-color="#9aa6ff" />
      <stop offset="0.55" stop-color="#6a5cff" />
      <stop offset="1" stop-color="#4b4df5" />
    </linearGradient>
  </defs>
  <rect x="8" y="8" width="1008" height="1008" rx="236" fill="url(#{id}-bg)" stroke="#4a63e6" stroke-opacity="0.55" stroke-width="10" />
  <rect x="180" y="228" width="236" height="568" rx="118" fill="url(#{id}-l)" />
  <rect x="608" y="228" width="236" height="568" rx="118" fill="url(#{id}-r)" />
  <path d="M298 356 L726 688" stroke="#0a1a6a" stroke-opacity="0.28" stroke-width="244" stroke-linecap="round" />
  <path d="M298 346 L726 678" stroke="url(#{id}-d)" stroke-width="236" stroke-linecap="round" />
</svg>

<style>
  .logo {
    display: block;
    flex: none;
    border-radius: 23%;
  }
</style>
