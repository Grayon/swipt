import fs from "node:fs";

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
  hooks: {
    "build:done"() {
      const source = new URL("../cli/locales/", import.meta.url);
      const target = new URL("./dist/locales/", import.meta.url);
      for (const entry of fs.readdirSync(source, { withFileTypes: true })) {
        if (!entry.isDirectory()) {
          continue;
        }
        const table = JSON.parse(
          fs.readFileSync(
            new URL(`${entry.name}/translation.json`, source),
            "utf8",
          ),
        );
        const dir = new URL(`${entry.name}/`, target);
        fs.mkdirSync(dir, { recursive: true });
        fs.writeFileSync(
          new URL("translation.json", dir),
          `${JSON.stringify({
            availability: table.availability,
            metro: table.metro,
            project: table.project,
          })}\n`,
        );
      }
    },
  },
});
