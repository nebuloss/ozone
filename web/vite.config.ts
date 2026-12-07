import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// `npm run dev` proxies the API to an `ozone ui` running locally, so the
// app can be worked on with hot reload against a real agent.
export default defineConfig({
  base: '/',
  plugins: [react(), tailwindcss()],
  server: {
    proxy: { '/api': process.env.OZONE_UI ?? 'http://127.0.0.1:2080' },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2022',
    // One script and one stylesheet: the page loads with no waterfall,
    // and the CSP allows nothing inline.
    cssCodeSplit: false,
    modulePreload: { polyfill: false },
  },
})
