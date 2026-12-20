import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  // properti 'test' untuk vitest tidak ada di tipe UserConfig vite; cast aman karena vitest membacanya saat runtime

  // P0: app siswa di-serve produksi di bawah /exam/ (nginx web/Dockerfile.web) —
  // base wajib agar aset, sw.js, dan manifest tidak root-absolute (PWA rusak tanpanya).
  base: '/exam/',
  plugins: [react()],
  server: {
    port: 5174,
    proxy: { '/api': (globalThis as any).process?.env?.DEV_API_PROXY || 'http://127.0.0.1:8080' },
  },
  build: { outDir: 'dist', sourcemap: false },
  test: { environment: 'node', include: ['src/**/*.test.ts'] },
} as any);
