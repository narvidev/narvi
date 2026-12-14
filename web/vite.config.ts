// §12.1's own SPA-no-SSR-no-BFF architecture, wired up here: Vite builds a
// static bundle (`npm run build`), which cmd/control-plane embeds via
// go:embed and serves on the SAME port as the REST/WS API (see
// internal/adapters/inbound/webui's own doc comment for the embed side).
// The dev server proxies /api, /auth and /ws to a locally-running control
// plane. Without it `npm run dev` cannot reach a backend at all: Vite answers
// every unmatched path with index.html, so the app's first /api/me call gets
// HTML where JSON was expected. §12.1's single-port story is a PRODUCTION
// property (go:embed into the binary); dev needs this proxy to reproduce it.
// NARVI_DEV_BACKEND overrides the target for a non-default local port.
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { tanstackRouter } from '@tanstack/router-plugin/vite'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

const here = path.dirname(fileURLToPath(import.meta.url))

// https://vite.dev/config/
const devBackend = process.env.NARVI_DEV_BACKEND ?? 'http://localhost:8080'

// The demo (`npm run demo`, web/README.md "Demo mode"): demo.html and
// everything under src/demo/. It runs on the dev server alone and must
// never reach the production bundle -- see demoStaysOutOfTheBuild below.
const demoEntry = path.resolve(here, 'demo.html')
const demoSources = path.resolve(here, 'src/demo') + path.sep

/**
 * demoStaysOutOfTheBuild fails `vite build` when the bundle it writes holds
 * demo.html or any module under src/demo/: the demo's fake backend answers
 * every API call in the browser, so one stray import from the app would
 * ship a fake server, fictional data and the persona switcher to every
 * deployment. Checked on the bundle Rollup actually emits (every chunk's
 * module list, every emitted file name), not on the import graph as it
 * should be, so any path in -- a static import, a dynamic one, a new
 * build input -- is caught.
 */
function demoStaysOutOfTheBuild(): Plugin {
  return {
    name: 'narvi:demo-stays-out-of-the-build',
    apply: 'build',
    generateBundle(_options, bundle) {
      const leaks: string[] = []
      for (const [fileName, output] of Object.entries(bundle)) {
        if (path.basename(fileName) === path.basename(demoEntry)) leaks.push(fileName)
        if (output.type !== 'chunk') continue
        for (const id of output.moduleIds) {
          const file = id.split('?')[0] ?? id
          if (file === demoEntry || file.startsWith(demoSources)) leaks.push(`${fileName} <- ${path.relative(here, file)}`)
        }
      }
      if (leaks.length > 0) {
        this.error(`the demo reached the production bundle (web/README.md "Demo mode"):\n  ${leaks.join('\n  ')}`)
      }
    },
  }
}

/** isSafeNext mirrors auth/returnTo.ts's rule for the demo's sign-in redirect: a same-origin path, never a protocol-relative one. */
function isSafeNext(next: string | null): next is string {
  return next !== null && next.startsWith('/') && !next.startsWith('//') && !next.startsWith('/\\')
}

/**
 * demoDevServer serves the demo in `vite --mode demo`: every page
 * navigation gets demo.html (whose script installs the fake backend before
 * the app boots), so a reload on /sessions or /session/<id> stays in the
 * demo; the GitHub and SSO sign-in links, which are real navigations,
 * come straight back signed in (a reload starts the demo signed in); and
 * a navigation to an API path, which only the control plane serves, gets
 * a plain 404 instead of the app.
 */
function demoDevServer(): Plugin {
  return {
    name: 'narvi:demo-dev-server',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const accept = req.headers.accept ?? ''
        if (req.method !== 'GET' || !accept.includes('text/html') || req.url === undefined) return next()
        const url = new URL(req.url, 'http://demo.invalid')
        if (url.pathname === '/auth/github/login' || url.pathname === '/auth/oidc/login') {
          const target = url.searchParams.get('next')
          res.statusCode = 302
          res.setHeader('Location', isSafeNext(target) ? target : '/')
          res.end()
          return
        }
        if (url.pathname.startsWith('/api/') || url.pathname.startsWith('/auth/') || url.pathname.startsWith('/sessions/')) {
          res.statusCode = 404
          res.setHeader('Content-Type', 'text/plain; charset=utf-8')
          res.end('Not served by the demo: a deployment answers this path from the control plane.\n')
          return
        }
        if (path.extname(url.pathname) !== '') return next()
        req.url = '/demo.html'
        next()
      })
    },
  }
}

export default defineConfig(({ mode }) => ({
  server:
    mode === 'demo'
      ? // The demo answers every API call in the browser: nothing is
        // proxied, so no request can reach a backend by accident.
        {}
      : {
          proxy: {
            // The three prefixes the SPA actually calls. Deliberately NOT a
            // catch-all: Vite must keep serving the app's own routes itself, and
            // proxying everything would send them to a backend that answers 404.
            '/api': { target: devBackend, changeOrigin: true },
            '/auth': { target: devBackend, changeOrigin: true },
            '/ws': { target: devBackend, changeOrigin: true, ws: true },
          },
        },
  plugins: [
    // Must run BEFORE @vitejs/plugin-react (TanStack Router's own documented
    // ordering requirement): it rewrites src/routes/**/*.tsx into route
    // definitions and regenerates src/routeTree.gen.ts (gitignored --
    // regenerated by this plugin on every `vite dev`/`vite build`, so a
    // fresh checkout never needs it committed) before the React transform
    // sees the resulting JSX.
    tanstackRouter({ target: 'react', autoCodeSplitting: true }),
    react(),
    mode === 'demo' && demoDevServer(),
    demoStaysOutOfTheBuild(),
  ],
  resolve: {
    alias: {
      // §12.1's data layer ("no hand-written response types anywhere"):
      // every generated file under contracts/gen/ts/ is exposed to web/src
      // under this one stable specifier rather than a relative path whose
      // "../" count depends on how deep the importing file happens to
      // live (and breaks silently -- wrong file, not a compile error -- if
      // that file ever moves). contracts/ is its own separate npm project
      // (@narvi/contracts, contracts/package.json's own description: "does
      // not make the repo root an npm project; phase 6 brings its own
      // frontend package"), not an npm workspace dependency of web/, so
      // this alias, mirrored in tsconfig.app.json's own "paths" (for
      // tsc -b) and vitest.config.ts (for tests), is what actually wires
      // the two projects together. See web/README.md's own "Generated
      // contracts" section for the full "why an alias, not a relative
      // path or a workspace dependency" writeup.
      '@narvi/contracts': path.resolve(here, '../contracts/gen/ts'),
    },
  },
  build: {
    // Points DIRECTLY at internal/adapters/inbound/webui/dist -- the exact
    // directory that package's own `//go:embed all:dist` directive (see
    // assets_embed.go) reads from -- rather than the more conventional
    // web/dist. This is not a stylistic choice: go:embed's own directive
    // syntax forbids a pattern that walks outside the Go package's own
    // directory (no `..` allowed at all), so the embed source cannot live
    // under web/ unless it is EITHER copied there as an extra build step,
    // or Vite is pointed at it directly. Pointing Vite here needs no
    // separate copy/sync step, and no second on-disk copy of the build to
    // ever drift out of sync with the one go:embed actually reads.
    outDir: path.resolve(here, '../internal/adapters/inbound/webui/dist'),
    // Required whenever outDir resolves outside Vite's own project root
    // (here, web/) -- Vite refuses to silently empty a directory it does
    // not consider "its own" otherwise, as a safety rail against wiping
    // something unrelated.
    emptyOutDir: true,
  },
}))
