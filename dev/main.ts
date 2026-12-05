import { spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { buildExpoModulesCore } from "./expo-modules-core";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

function run(command: string, args: string[], env?: NodeJS.ProcessEnv) {
  const result = spawnSync(command, args, {
    cwd: root,
    env: { ...process.env, ...env },
    stdio: "inherit",
  });
  if (result.error) {
    throw result.error;
  }
  if (result.status !== 0) {
    throw new Error(
      `${[command, ...args].join(" ")} exited with ${result.status ?? `signal ${result.signal}`}`,
    );
  }
}

interface FlavoredSlice {
  platform: string;
  variant: string | null;
  libraryIdentifier: string;
  binaryPath: string;
}

interface FlavoredFramework {
  frameworkName: string;
  executableName: string;
  artifactRelativePath: string;
  slices: FlavoredSlice[];
}

function buildFrameworkStubs() {
  const xcframeworks = path.join(root, "build/xcframeworks");
  const manifest: { frameworks: FlavoredFramework[] } = JSON.parse(
    fs.readFileSync(
      path.join(xcframeworks, "flavored-frameworks.json"),
      "utf8",
    ),
  );
  const jsiRoot = path.join(
    root,
    "build/expo-modules-core/jsi/Products/ExpoModulesJSI.xcframework",
  );
  const flavors = ["debug", "release"] as const;

  const entries: {
    flavor: string;
    frameworkName: string;
    executableName: string;
    binaries: string[];
  }[] = [];

  for (const flavor of flavors) {
    for (const fw of manifest.frameworks) {
      const iosSlices = fw.slices.filter(
        (s) =>
          s.platform === "ios" &&
          (s.variant === null || s.variant === "simulator"),
      );
      if (iosSlices.length === 0) {
        continue;
      }
      entries.push({
        flavor,
        frameworkName: fw.frameworkName,
        executableName: fw.executableName,
        binaries: iosSlices.map((s) =>
          path.join(
            xcframeworks,
            flavor,
            fw.artifactRelativePath,
            s.libraryIdentifier,
            s.binaryPath,
          ),
        ),
      });
    }
    entries.push({
      flavor,
      frameworkName: "ExpoModulesJSI",
      executableName: "ExpoModulesJSI",
      binaries: ["ios-arm64", "ios-arm64_x86_64-simulator"].map((slice) =>
        path.join(jsiRoot, slice, "ExpoModulesJSI.framework/ExpoModulesJSI"),
      ),
    });
  }

  const hash = crypto.createHash("sha256");
  for (const entry of entries) {
    hash.update(`${entry.flavor}:${entry.frameworkName}\0`);
    for (const bin of entry.binaries) {
      const st = fs.statSync(bin);
      hash.update(`${bin}:${st.size}:${st.mtimeMs}\0`);
    }
  }
  const stamp = hash.digest("hex");
  const stubsRoot = path.join(xcframeworks, "stubs");
  const stampFile = path.join(stubsRoot, ".stamp");
  if (
    fs.existsSync(stampFile) &&
    fs.readFileSync(stampFile, "utf8") === stamp
  ) {
    return;
  }

  const tmp = path.join(xcframeworks, ".stubs-tmp");
  fs.rmSync(tmp, { recursive: true, force: true });
  fs.mkdirSync(tmp, { recursive: true });
  try {
    fs.rmSync(stubsRoot, { recursive: true, force: true });
    for (const entry of entries) {
      const outDir = path.join(
        stubsRoot,
        entry.flavor,
        `${entry.frameworkName}.framework`,
      );
      fs.mkdirSync(outDir, { recursive: true });
      const tbds = entry.binaries.map((bin, idx) => {
        const tbd = path.join(
          tmp,
          `${entry.flavor}-${entry.frameworkName}-${idx}.tbd`,
        );
        run("xcrun", ["tapi", "stubify", bin, "-o", tbd]);
        return tbd;
      });
      const outTbd = path.join(outDir, `${entry.executableName}.tbd`);
      if (tbds.length === 1) {
        fs.copyFileSync(tbds[0], outTbd);
      } else {
        run("xcrun", ["tapi", "archive", "--merge", ...tbds, "-o", outTbd]);
      }
    }
    fs.writeFileSync(stampFile, stamp);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

const frameworks = () => {
  run("bun", ["install", "--frozen-lockfile"]);
  const update = () =>
    run("node", [
      "node_modules/react-native/scripts/setup-apple-spm.js",
      "update",
      "--product-name",
      "Swipt",
      "--yes",
    ]);
  update();
  if (buildExpoModulesCore()) {
    update();
  }
  buildFrameworkStubs();
};

const commands = [
  ["frameworks", "Install the React Native frameworks"],
  ["install [-d NAME|ID]", "Build Swipt and install it on the device"],
];

const usage = `usage: bun dev COMMAND

commands:
${commands.map(([use, help]) => `  ${use.padEnd(26)}${help}`).join("\n")}`;

const [command, ...rest] = process.argv.slice(2);

switch (command) {
  case "frameworks":
    try {
      frameworks();
    } catch (error) {
      console.error(
        "error:",
        error instanceof Error ? error.message : String(error),
      );
      process.exitCode = 1;
    }
    break;
  case "install": {
    for (const signal of ["SIGINT", "SIGTERM"] as const) {
      process.on(signal, () => {});
    }
    const result = spawnSync(
      "go",
      ["run", "./internal/cmd/dev_install", ...rest],
      {
        cwd: root,
        stdio: "inherit",
      },
    );
    if (result.error) {
      console.error("error:", result.error.message);
      process.exit(1);
    }
    process.exit(result.status ?? 1);
    break;
  }
  default:
    console.log(usage);
    process.exitCode = command === undefined ? 0 : 2;
}
