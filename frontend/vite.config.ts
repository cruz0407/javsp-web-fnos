import { fileURLToPath } from 'node:url';
import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

export default defineConfig({
  base: '/assets/next/',
  plugins: [react()],
  build: {
    outDir: fileURLToPath(new URL('../javsp_web/web/assets/next/', import.meta.url)),
    emptyOutDir: true,
    cssCodeSplit: false,
    rollupOptions: {
      input: fileURLToPath(new URL('src/main.tsx', import.meta.url)),
      output: {
        entryFileNames: 'app.js',
        assetFileNames: asset => asset.names.some(name => name.endsWith('.css')) ? 'app.css' : '[name]-[hash][extname]',
      },
    },
  },
});
