import { defineConfig, loadEnv, type ProxyOptions } from 'vite'

// The daemon refuses a browser fetch on /v1. The proxy removes these headers only for a request of the
// dev page itself, so another web page cannot use the proxy.
function devProxy(target: string): ProxyOptions {
  return {
    target,
    changeOrigin: true,
    ws: true,
    configure(proxy) {
      proxy.on('proxyReq', (out, req) => {
        if (req.headers['sec-fetch-site'] !== 'same-origin') return
        for (const name of ['origin', 'sec-fetch-site', 'sec-fetch-mode', 'sec-fetch-dest']) {
          out.removeHeader(name)
        }
      })
      proxy.on('proxyReqWs', (out, req) => {
        if (req.headers.origin === `http://${req.headers.host}`) out.removeHeader('origin')
      })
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
