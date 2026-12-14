import { readFileSync } from 'node:fs';
import { defineConfig, type Plugin } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// theme.js must run before first paint, and the CSP forbids inline scripts,
// so it ships as a plain (non-module, non-bundled) file at /theme.js.
function themeScript(): Plugin {
  return {
    name: 'nook-theme-script',
    apply: 'build',
    transformIndexHtml: {
      order: 'pre',
      handler: (html) => html.replace('/src/lib/theme.js', '/theme.js'),
    },
    generateBundle() {
      this.emitFile({
        type: 'asset',
        fileName: 'theme.js',
        source: readFileSync(new URL('./src/lib/theme.js', import.meta.url), 'utf8'),
      });
    },
  };
}

// Two builds from one config: `vite build --mode app` (private SPA) and
// `vite build --mode public` (transfer pages only). Their asset prefixes
// differ so the public listener can serve its own and nothing else.
export default defineConfig(({ mode }) => {
  const isPublic = mode === 'public';
  return {
    plugins: [svelte(), themeScript()],
    publicDir: false,
    build: {
      outDir: isPublic ? 'dist/public' : 'dist/app',
      assetsDir: isPublic ? 'p-assets' : 'assets',
      emptyOutDir: true,
      // Never inline assets as data: URLs in JS; keep everything a real file.
      assetsInlineLimit: 0,
      modulePreload: { polyfill: false },
      rollupOptions: { input: isPublic ? 'public.html' : 'app.html' },
    },
    server: {
      proxy: { '/api': 'http://127.0.0.1:8080', '/healthz': 'http://127.0.0.1:8080' },
    },
  };
});
