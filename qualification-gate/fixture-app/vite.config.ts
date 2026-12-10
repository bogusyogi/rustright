import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// Tauri dev server: fixed port (must equal tauri.conf.json build.devUrl), no clearScreen so cargo
// output stays visible.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  clearScreen: false,
  server: {
    host: "127.0.0.1",
    port: 5190,
    strictPort: true,
    watch: { ignored: ["**/.cache/**", "**/dist/**", "**/target/**", "**/src-tauri/binaries/**"] },
  },
  // Production build: `debugger` statements are dropped (Adrian's ruling K7, orthic#35); `console` stays. Vite 8's Oxc
  // minifier drops them by default; this keeps it so if the defaults change.
  build: {
    outDir: "dist",
    target: "es2021",
    emptyOutDir: true,
    minify: "oxc",
    rolldownOptions: { output: { minify: { compress: { dropDebugger: true, dropConsole: false } } } },
  },
});
