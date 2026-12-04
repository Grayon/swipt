import { defineConfig } from "tsdown";

export default defineConfig({
  entry: ["src/builder.ts"],
  deps: {
    onlyBundle: false,
  },
  format: "esm",
  platform: "node",
  target: "node22",
  fixedExtension: false,
  sourcemap: true,
});
