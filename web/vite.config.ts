import { defineConfig, loadEnv, type ProxyOptions } from 'vite'

// The daemon refuses a browser fetch on /v1. The proxy removes the browser headers only for a request of
// the dev page itself, so another web page cannot use the proxy.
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
      for (const name of ['origin', 'sec-fetch-site', 'sec-fetch-mode', 'sec-fetch-dest']) delete h[name]
    },
  }
}

export default defineConfig(({ mode }) => {
  const daemon = loadEnv(mode, '.', '').OVERSIRE_DEV_DAEMON
  return {
    base: '/ui/',
    build: { outDir: 'dist', emptyOutDir: true, assetsInlineLimit: 0, sourcemap: false, target: 'es2022' },
    server: daemon ? { proxy: { '/v1': devProxy(daemon) } } : {},
  }
})
