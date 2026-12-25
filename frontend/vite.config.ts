import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import wails from "@wailsio/runtime/plugins/vite";

const PROD_CSP =
  "default-src 'self'; script-src 'self' http://wails.localhost:* wails:; style-src 'self' http://wails.localhost:* wails:; img-src 'self' data: http://wails.localhost:* wails:; font-src 'self' data:; connect-src 'self' http://wails.localhost:* wails:; object-src 'none'; base-uri 'self'; form-action 'self'";

const DEV_CSP =
  "default-src 'self'; script-src 'self' 'unsafe-inline' http://wails.localhost:* wails:; style-src 'self' 'unsafe-inline' http://wails.localhost:* wails:; img-src 'self' data: http://wails.localhost:* wails:; font-src 'self' data:; connect-src 'self' ws://127.0.0.1:* ws://localhost:* http://wails.localhost:* wails:; object-src 'none'; base-uri 'self'; form-action 'self'";

function cspPlugin(isServe: boolean): Plugin {
  return {
    name: "debrowser-csp",
    transformIndexHtml() {
      return [
        {
          tag: "meta",
          attrs: {
            "http-equiv": "Content-Security-Policy",
            content: isServe ? DEV_CSP : PROD_CSP,
          },
          injectTo: "head",
        },
      ];
    },
  };
}

// https://vitejs.dev/config/
export default defineConfig(({ command }) => ({
  server: {
    host: "127.0.0.1",
    port: Number(process.env.WAILS_VITE_PORT) || 9245,
    strictPort: true,
  },
  plugins: [react(), tailwindcss(), wails("./bindings"), cspPlugin(command === "serve")],
}));
