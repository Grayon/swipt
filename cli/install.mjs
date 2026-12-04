import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const cliDir = fs.realpathSync(path.dirname(fileURLToPath(import.meta.url)));

function usesNodeShim() {
  return /\b(?:yarn|pnpm)\//.test(process.env.npm_config_user_agent ?? "");
}

function resolveNativeBinary() {
  const target = `${process.platform}-${process.arch}`;
  const exe = process.platform === "win32" ? "swipt.exe" : "swipt";
  const pkg = `@swipt/driver-${target}`;
  const require = createRequire(import.meta.url);
  try {
    return require.resolve(`${pkg}/${exe}`);
  } catch {}
  for (const candidate of [
    path.join(cliDir, "..", `driver-${target}`, exe),
    path.join(cliDir, "node_modules", "@swipt", `driver-${target}`, exe),
  ]) {
    if (fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return undefined;
}

if (
  process.platform !== "win32" &&
  !usesNodeShim() &&
  !fs.existsSync(path.join(cliDir, "..", "go.mod"))
) {
  const nativeBin = resolveNativeBinary();
  if (nativeBin !== undefined) {
    const dest = path.join(cliDir, "bin", "swipt");
    const temp = path.join(cliDir, "bin", `.swipt-${process.pid}`);
    try {
      try {
        fs.linkSync(nativeBin, temp);
      } catch {
        fs.copyFileSync(nativeBin, temp);
      }
      fs.chmodSync(temp, 0o755);
      fs.renameSync(temp, dest);
    } catch {
      try {
        fs.unlinkSync(temp);
      } catch {}
    }
  }
}
