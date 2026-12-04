import { defineConfig } from "vitest/config";
import { svelte } from "@sveltejs/vite-plugin-svelte";

// JSX is handled via tsconfig.json ("jsx": "react-jsx",
// "jsxImportSource": "preact"); no bundler JSX override is needed here.
export default defineConfig({
  plugins: [svelte()],
  resolve: {
    conditions: ["browser"],
  },
  test: {
    environment: "jsdom",
    globals: true,
    include: ["src/**/*.test.{ts,tsx}"],
    // The components import stylesheets for their side effects only; the tests
    // never assert on styling, so skip CSS processing.
    css: false,
  },
});
