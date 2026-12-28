import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development the UI runs on Vite's port and forwards API calls to the Go server.
// A build empties dist first; public/.gitkeep is copied back so the folder Go embeds always exists.
export default defineConfig({
  plugins: [react()],
  server: { proxy: { "/api": process.env.API_URL || "http://localhost:8080" } },
  build: { outDir: "dist", emptyOutDir: true },
});
