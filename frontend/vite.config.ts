import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { VitePWA } from 'vite-plugin-pwa'
import path from 'node:path'
import { collectOfflinePrecacheFiles, filterOfflinePrecacheEntries } from './src/lib/offlinePrecache'

let offlineJavaScript: Set<string> | undefined
const offlineGraphPlugin: Plugin = {
  name: 'flowcbt-offline-precache-graph',
  apply: 'build',
  buildStart() { offlineJavaScript = undefined },
  generateBundle(_options, bundle) {
    offlineJavaScript = collectOfflinePrecacheFiles(bundle)
  },
}

export default defineConfig({
  resolve: { alias: { '@': path.resolve(__dirname, 'src') } },
  plugins: [
    offlineGraphPlugin,
    react(),
    tailwindcss(),
    VitePWA({
      // Satu service worker manual dipakai untuk precache + push. Jangan
      // menambahkan runtime caching API di generateSW maupun injectManifest.
      strategies: 'injectManifest',
      srcDir: 'src',
      filename: 'sw.ts',
      registerType: 'prompt',
      // Registrasi manual di pwaRegister.ts: satu controller dan prompt consent.
      injectRegister: false,
      // Ikon sudah tercakup glob di bawah; jangan tambahkan entri keduanya.
      includeManifestIcons: false,
      injectManifest: {
        globPatterns: ['**/*.{js,css,html,svg,png,woff2,webmanifest}'],
        // Web manifest selalu ditambahkan plugin sebagai additionalManifestEntries.
        globIgnores: ['**/manifest.webmanifest'],
        maximumFileSizeToCacheInBytes: 5 * 1024 * 1024,
        manifestTransforms: [
          async entries => ({
            manifest: filterOfflinePrecacheEntries(entries, offlineJavaScript),
            warnings: [],
          }),
        ],
      },
      manifest: {
        id: 'flowcbt-siswa',
        name: 'Nilayku Siswa',
        short_name: 'Nilayku',
        description: 'Nilayku — Ujian tenang, nilai jelas. Ujian online yang tetap jalan walau internet putus.',
        lang: 'id',
        start_url: '/s/login',
        scope: '/s/',
        theme_color: '#1957bb',
        background_color: '#f9fafb',
        display: 'standalone',
        orientation: 'portrait',
        icons: [
          { src: '/pwa-192.png', sizes: '192x192', type: 'image/png', purpose: 'any' },
          { src: '/pwa-512.png', sizes: '512x512', type: 'image/png', purpose: 'any' },
          { src: '/pwa-512.png', sizes: '512x512', type: 'image/png', purpose: 'maskable' },
        ],
      },
    }),
  ],
  server: {
    // Dev server HANYA untuk lokal: endpoint transform/HMR-nya berbahaya bila
    // terbuka ke internet. Untuk akses publik pakai build statis/webserve.
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': {
        target: process.env.VITE_PROXY_TARGET || 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
    },
  },
  build: { outDir: 'dist', sourcemap: false },
})
