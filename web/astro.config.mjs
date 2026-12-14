import { defineConfig } from 'astro/config';

export default defineConfig({
  output: 'static',
  build: { format: 'directory' },
  // Dev: proxy the API to a locally running pibod.
  vite: { server: { proxy: { '/api': 'http://localhost:8080' } } },
});
