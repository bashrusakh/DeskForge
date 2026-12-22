import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const projectRoot = fileURLToPath(new URL('.', import.meta.url))
const repoRoot = resolve(projectRoot, '..')
const devApiTarget = process.env.VITE_DEV_API_TARGET || 'http://127.0.0.1:21114'

const proxyTarget = (extra = {}) => ({ target: devApiTarget, changeOrigin: true, ...extra })

export default defineConfig({
  base: '/webclient/ui/',
  root: projectRoot,
  plugins: [vue()],
  resolve: {
    alias: [
      { find: '@core', replacement: resolve(repoRoot, 'api/resources/web/js/src') },
      { find: '@deskforge/api-client', replacement: resolve(repoRoot, 'packages/api-client/src') },
      { find: '@', replacement: resolve(projectRoot, 'src') },
    ],
  },
  server: {
    port: 8889,
    fs: {
      allow: [repoRoot],
    },
    proxy: {
      '/webclient-config': proxyTarget(),
      '/api': proxyTarget(),
      '/ws': proxyTarget({ ws: true }),
      '/webclient/ogvjs-1.8.6': proxyTarget(),
      '/webclient/yuv.js': proxyTarget(),
      '/webclient/yuv.wasm': proxyTarget(),
      '/webclient/libopus.js': proxyTarget(),
      '/webclient/libopus.wasm': proxyTarget(),
      '/webclient/yuv-canvas-1.2.6.js': proxyTarget(),
    },
  },
  build: {
    target: 'es2020',
    outDir: '../api/resources/web/ui',
    emptyOutDir: true,
    sourcemap: false,
  },
})
