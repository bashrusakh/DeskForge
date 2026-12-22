import { defineConfig, loadEnv } from 'vite'
import * as path from 'path'
import vue from '@vitejs/plugin-vue'

let alias = {
  '@': path.resolve(__dirname, './src'),
  '@deskforge/api-client': path.resolve(__dirname, '../packages/api-client/src'),
  'vue$': 'vue/dist/vue.runtime.esm-bundler.js',
}

const conf = env => ({
  base: './', // index.html文件所在位置
  root: './', // js导入的资源路径，src
  server: {
    open: true,
    port: env.VITE_DEV_PORT,
    fs: {
      // @deskforge/api-client resolves to ../packages/api-client/src.
      allow: [path.resolve(__dirname, '..')],
    },
    proxy: Object.fromEntries(
      // Swagger's same-origin Try it out also uses the native client API.
      [...new Set([env.VITE_SERVER_API, '/api', '/swagger', '/admin/swagger'])].map(prefix => [
        prefix, { target: env.VITE_SERVER_PATH, changeOrigin: true },
      ])
    ),
  },
  build: {
    target: 'es2020',

    manifest: false, // 是否产出maifest.json
    sourcemap: false, // 是否产出soucemap.json
    emptyOutDir: true,
    outDir: 'dist', // 产出目录
    rolldownOptions: {
      output: {
        manualChunks (id) {
          if (id.includes('node_modules')) {
            const arr = id.toString().split('node_modules/')[1].split('/')
            switch (arr[0]) {
              case '@popperjs':
              case '@vue':
              case 'element-plus':
              case '@element-plus':
                return '_' + arr[0]
              default :
                return '__vendor'
            }
          }
        },
        chunkFileNames: 'static/chunk/[name]-[hash].js',
        entryFileNames: 'static/entry/[name]-[hash].js',
        assetFileNames: 'static/[ext]/[name]-[hash].[ext]'
      },
    },
  },
  css: {
    preprocessorOptions: {
      scss: {
        javascriptEnabled: true,
      },
    },
  },
  resolve: {
    alias,
  },
  plugins: [
    vue(),
  ],
})

// https://vitejs.dev/config/
export default defineConfig(({ mode }) => conf(loadEnv(mode, process.cwd(), '')))
