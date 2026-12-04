import { spawnSync } from "node:child_process";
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
