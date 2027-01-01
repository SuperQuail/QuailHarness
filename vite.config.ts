import { readFileSync } from 'node:fs'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// Both desktop pages also run directly from file://, where ES module imports are blocked.
const desktop: Plugin = {
  name: 'quail-desktop-pages',
  transformIndexHtml: {
    order: 'pre',
    handler(html, ctx) {
      if (!ctx.server) return html
      return html
        .replace('<link rel="stylesheet" href="./dist/app.css" />', '')
        .replace(
          '<script defer src="./dist/app.js"></script>',
          '<script type="module" src="/src/main.tsx"></script>',
        )
    },
  },
  generateBundle() {
    for (const fileName of ['index.html', 'settings.html']) {
      const source = readFileSync(fileName, 'utf8').replaceAll('./dist/', './')
      this.emitFile({ type: 'asset', fileName, source })
    }
  },
}

export default defineConfig(({ command }) => ({
  base: './',
  plugins: [desktop, react(), tailwindcss()],
  // The dev entry is injected by transformIndexHtml, outside Vite's initial HTML scan.
  optimizeDeps: { entries: ['src/main.tsx'] },
  define: command === 'build' ? { 'process.env.NODE_ENV': JSON.stringify('production') } : {},
  build: {
    lib: {
      entry: 'src/main.tsx',
      formats: ['iife'],
      name: 'QuailDesktop',
      fileName: () => 'app.js',
      cssFileName: 'app',
    },
    target: 'es2022',
  },
}))
