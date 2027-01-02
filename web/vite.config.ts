import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  base: "/painel/",
  plugins: [react()],
  // A política de segurança do painel recusa data: em fontes e scripts, então nada é embutido.
  build: { assetsInlineLimit: 0, emptyOutDir: true },
  server: { proxy: { "/painel/api": { target: process.env.CHRONOMEM_DEV_API ?? "http://127.0.0.1:8080" } } },
});
