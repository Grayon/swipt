import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

// npm links bins after preinstall, and on Windows its shims run the shebang
// program, which fails when sh.exe is not in PATH.
if (
  process.platform === "win32" &&
  !fs.existsSync(new URL("../go.mod", import.meta.url))
) {
  const launcher = fileURLToPath(new URL("bin/swipt", import.meta.url));
  const temp = path.join(path.dirname(launcher), `.swipt-${process.pid}`);
  try {
    fs.writeFileSync(
      temp,
      fs.readFileSync(launcher, "utf8").replace(/^#!.*/, "#!/usr/bin/env node"),
    );
    fs.renameSync(temp, launcher);
  } catch {
    try {
      fs.unlinkSync(temp);
    } catch {}
  }
}
