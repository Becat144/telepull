import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

const target = 'http://127.0.0.1:18880'
export default defineConfig({
  base: './',
  plugins: [vue()],
  build: { outDir: '../internal/server/webdist', emptyOutDir: true },
  server: { proxy: { '/api': target, '/ws': { target, ws: true } } },
})
