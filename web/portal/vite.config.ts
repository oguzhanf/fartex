import { loadEnv } from "vite";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// `server` is read by `vite dev` and `vite preview` only. `vite build` ignores it, so the production bundle is unchanged.
//   FARTEX_API_TARGET  where the stack is, from where vite runs (default http://127.0.0.1:7780;
//                      `http://host.docker.internal:7780` when vite runs in a container)
//   FARTEX_API_HOST    the host name to give the stack (default 127.0.0.1:7780). The gateway accepts only
//                      127.0.0.1 and localhost, and only a same-origin Origin.
//   FARTEX_DEV_MOCK    set it to add a made-up large case at #/cases/mock-huge (and the AI case mock-ai).
//                      Set it to `session` to also answer the sign-in and status routes, so no stack is needed.
//   FARTEX_DEV_POLL    set it when the sources are a bind mount from Windows into a container (no file events)
export default defineConfig(async ({ mode }) => {
  const env = loadEnv(mode, ".", "FARTEX_");
  const target = env.FARTEX_API_TARGET ?? "http://127.0.0.1:7780";
  const host = env.FARTEX_API_HOST ?? "127.0.0.1:7780";
  // Loaded only when asked for: a normal dev run or build never reads it.
  const mock = env.FARTEX_DEV_MOCK ? [(await import("./devmock.ts")).mockApi({ session: env.FARTEX_DEV_MOCK === "session" })] : [];
  return {
    // FARTEX_DEV_MOCK=1 adds the made-up case `mock-huge` to the dev and preview servers (see devmock.ts). Never in the build.
    plugins: [react(), ...mock],
    server: {
      proxy: { "/api": { target, headers: { host, origin: `http://${host}` } } },
      watch: env.FARTEX_DEV_POLL ? { usePolling: true, interval: 300 } : undefined,
    },
    preview: { proxy: { "/api": { target, headers: { host, origin: `http://${host}` } } } },
    build: { outDir: "dist", sourcemap: false },
    test: {
      environment: "node",
      include: ["src/**/*.test.ts", "scripts/**/*.test.mjs"],
      // tokens.test.ts reads src/styles/tokens.css as text.
      css: { include: [/tokens\.css/] },
    },
  };
});
