/// <reference types="vitest/config" />
import { defineConfig, loadEnv, type ProxyOptions } from 'vite'

// The daemon refuses a request of a different origin. The proxy gives the origin of the daemon only to a
// request of the dev page itself, so another web page cannot use the proxy.
function devProxy(target: string): ProxyOptions {
  return {
    target,
    changeOrigin: true,
    ws: true,
    // It sees each request and each WebSocket upgrade before the proxy sends it.
    bypass(req: { headers: Record<string, string | string[] | undefined> }) {
      const h = req.headers
      const own = h.upgrade ? h.origin === `http://${h.host}` : h['sec-fetch-site'] === 'same-origin'
      if (!own) return
      h.origin = new URL(target).origin
      for (const name of ['sec-fetch-site', 'sec-fetch-mode', 'sec-fetch-dest']) delete h[name]
    },
  }
}

export default defineConfig(({ mode }) => {
  const daemon = loadEnv(mode, '.', '').OVERSIRE_DEV_DAEMON
  return {
    base: '/ui/',
    test: { css: { include: [/tokens\.css/] } }, // contrast.test.ts reads the file
    build: {
      outDir: 'dist',
      emptyOutDir: true,
      assetsInlineLimit: 0,
      sourcemap: false,
      // A stack in the log then has the names of the functions.
      rolldownOptions: { output: { keepNames: true } },
      target: 'es2022',
      // These have light-dark(). For older ones, the build rewrites it, and color-scheme on a part fails.
      cssTarget: ['chrome123', 'edge123', 'firefox120', 'safari17.5'],
    },
    server: daemon ? { proxy: { '/v1': devProxy(daemon) } } : {},
  }
})
