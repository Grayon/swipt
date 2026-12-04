import path from "node:path";
import readline from "node:readline";

import { AvailabilityChecker } from "./availability";
import { buildProject, loadProject } from "./project";

const writeEnvelope = (payload: unknown) => {
  process.stdout.write(`${JSON.stringify(payload)}\n`);
};

const formatError = (error: unknown) =>
  error instanceof Error ? error.message : String(error);

console.log = console.error;

const [mode, rawRoot] = process.argv.slice(2);
const rootArg = path.resolve(rawRoot ?? ".");

if (mode === "build") {
  try {
    const result = await buildProject(rootArg);
    writeEnvelope({ result });
  } catch (error) {
    writeEnvelope({ error: formatError(error) });
    process.exitCode = 1;
  }
} else if (mode === "watch") {
  let project;
  try {
    project = loadProject(rootArg);
  } catch (error) {
    writeEnvelope({ error: formatError(error) });
    process.exit(1);
  }
  writeEnvelope({ project: { id: project.config.id, root: project.root } });
  const checker = new AvailabilityChecker();
  const lines = readline.createInterface({
    input: process.stdin,
    crlfDelay: Infinity,
  });
  try {
    for await (const line of lines) {
      if (line.trim() !== "build") {
        continue;
      }
      try {
        const result = await buildProject(project.root, checker);
        writeEnvelope({ result });
      } catch (error) {
        writeEnvelope({ error: formatError(error) });
      }
    }
  } finally {
    await checker.close();
  }
} else {
  writeEnvelope({ error: `unknown builder mode: ${mode ?? ""}` });
  process.exitCode = 2;
}
