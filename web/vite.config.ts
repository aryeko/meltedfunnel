import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

const server = process.env.SERVER ?? 'http://localhost:8000';

export default defineConfig({
  plugins: [react()],
  // The server's content policy allows no inline scripts and no data: URLs.
  build: { assetsInlineLimit: 0, modulePreload: { polyfill: false } },
  server: { proxy: { '/api': server, '^/i/': server } },
});
