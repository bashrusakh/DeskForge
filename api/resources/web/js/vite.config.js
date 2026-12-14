import { defineConfig } from 'vite';

export default defineConfig({
    build: {
        manifest: false,
        rolldownOptions: {
            output: {
                entryFileNames: `[name].js`,
                chunkFileNames: `[name].js`,
                assetFileNames: `[name].[ext]`,
            }
        }
    },
})