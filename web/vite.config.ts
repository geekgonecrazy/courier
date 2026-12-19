import { sveltekit } from '@sveltejs/kit/vite';
import { execSync } from 'node:child_process';
import { defineConfig } from 'vite';
import { SvelteKitPWA } from '@vite-pwa/sveltekit';

// Cache-bust ID for the deployed PWA. iOS caches the service-worker script
// itself, which is how installs get stuck on an old version — so every build
// gets an ID (git short hash) that's appended to the SW script URL and used
// as the precache revision for the app shell. `make web` sets it explicitly;
// plain `npm run build` asks git directly.
function buildId(): string {
  const fromEnv = process.env.BUILD_ID;
  if (fromEnv) return fromEnv;
  try {
    return execSync('git rev-parse --short HEAD').toString().trim();
  } catch {
    return Date.now().toString(36); // no git available — timestamp still busts
  }
}

const BUILD_ID = buildId();

export default defineConfig({
  define: {
    __BUILD_ID__: JSON.stringify(BUILD_ID)
  },
  plugins: [
    sveltekit(),
    SvelteKitPWA({
      registerType: 'autoUpdate',
      manifest: {
        name: 'Courier',
        short_name: 'Courier',
        description: 'Self-hosted mail and calendars',
        theme_color: '#5b9cff',
        background_color: '#0b1220',
        display: 'standalone',
        start_url: '/',
        icons: [
          {
            src: '/icons/icon-192.png',
            sizes: '192x192',
            type: 'image/png'
          },
          {
            src: '/icons/icon-512.png',
            sizes: '512x512',
            type: 'image/png'
          },
          {
            src: '/icons/icon-512-maskable.png',
            sizes: '512x512',
            purpose: 'maskable'
          }
        ]
      },
      // Custom service worker (src/service-worker.ts): precache the app
      // shell and keep API calls on the network — mail is never served from
      // a cache, and nothing is queued.
      strategies: 'injectManifest',
      injectManifest: {
        swSrc: 'src/service-worker.ts',
        swDest: 'service-worker.js',
        // Patterns are scoped to client/ on purpose: the plugin's glob
        // directory is .svelte-kit/output (BOTH build outputs), and unscoped
        // patterns sweep in server-build artifacts (server/_app/...) that
        // don't exist as real URLs — the precache then 404s at install.
        globPatterns: ['client/**/*.{js,css,html,svg,png,webp,woff2}'],
        // adapter-static writes index.html *after* vite-pwa builds the
        // precache manifest, so the SPA shell ('/') is missing from it. Add
        // it explicitly with the per-build revision (BUILD_ID) so the new SW
        // re-fetches the shell when we deploy.
        additionalManifestEntries: [{ url: '/', revision: BUILD_ID }]
      }
    })
  ],
  server: {
    proxy: {
      '/v1': {
        target: 'http://localhost:8080',
        changeOrigin: false
      }
    }
  }
});
