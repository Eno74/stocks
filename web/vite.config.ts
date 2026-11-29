import react from '@vitejs/plugin-react';
import { loadEnv, type ProxyOptions } from 'vite';
import { defineConfig } from 'vitest/config';
import { thirdPartyNotices } from './notices.mjs';

export default defineConfig(({ mode }) => {
  // The server serves web/dist from its own origin, so the page calls /api/... with no CORS and no server address.
  // `npm run dev` forwards /api to a local dev build of the server (go run -tags dev ./cmd/server).
  const env = loadEnv(mode, '.', 'STOCKS_');
  const apiTarget = env.STOCKS_API_PROXY ?? 'http://localhost:8092';
  const targetOrigin = new URL(apiTarget).origin;
  const proxy = {
    '/api': {
      target: apiTarget,
      changeOrigin: true,
      bypass(request) {
        // Translate only same-origin local requests; a foreign Origin is passed on unchanged
        // so the server's cross-site check keeps rejecting it.
        const origin = request.headers.origin;
        const host = request.headers.host;
        if (host && (origin === `http://${host}` || origin === `https://${host}`)) {
          request.headers.origin = targetOrigin;
        }
      },
    },
  } satisfies Record<string, ProxyOptions>;

  return {
    // Relative asset URLs keep the build independent of the path it is served from.
    base: './',
    plugins: [react(), thirdPartyNotices()],
    server: { proxy },
    preview: { proxy },
    test: { include: ['src/**/*.test.ts'] },
  };
});
