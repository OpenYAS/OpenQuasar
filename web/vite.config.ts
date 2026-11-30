import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwind from '@tailwindcss/vite';

export default defineConfig({
  base: './',
  plugins: [tailwind(), svelte()],
  server: { host: '127.0.0.1', proxy: { '/api': process.env.OQ_DEV_SERVER || 'http://127.0.0.1:18080' } },
  build: { target: 'es2022' },
});
