import { spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import readline from "node:readline";

import { checkout } from "./checkout";
import { label, sameName } from "./connection";
import { t } from "./i18n";
import {
  type Choice,
  type PromptContext,
  interactive,
  selectStream,
  step,
} from "./output";
import type { Passcode } from "./passcode";

const require = createRequire(import.meta.url);
const target = `${process.platform}-${process.arch}`;
const executable =
  process.platform === "win32" ? "swipt-driver.exe" : "swipt-driver";
const crashLogLimit = 64 * 1024;

export const failures = {
  deviceNotListed: "device_not_listed",
  locked: "locked",
  untrusted: "untrusted",
};

function driverPath() {
  if (checkout !== undefined) {
    return path.join(checkout, "build/driver", target, executable);
  }
  try {
    return path.join(
      path.dirname(require.resolve(`@swipt/driver-${target}/package.json`)),
      executable,
    );
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "MODULE_NOT_FOUND") {
      throw error;
    }
    return undefined;
  }
}

export const driverAvailable = () => {
  const file = driverPath();
  return file !== undefined && fs.existsSync(file);
};

export const diskImage = () =>
  path.dirname(require.resolve("@swipt/developer-disk-image/package.json"));

const usbmuxdHint =
  process.platform === "linux"
    ? t("driver.usbmuxdMissing")
    : process.platform === "win32"
      ? t("driver.appleMobileDeviceServiceMissing")
      : undefined;

interface Failure {
  code?: string;
  message: string;
}

type Line = { result: unknown } | { error: Failure };

export class DriverError extends Error {
  declare code: string | undefined;

  constructor({ code, message }: Failure) {
    super(
      code === "usbmuxd_unavailable" && usbmuxdHint !== undefined
        ? `${usbmuxdHint} (${message})`
        : code === "driver_running"
          ? t("driver.alreadyRunning")
          : message,
    );
    this.code = code;
  }
}

interface Invocation {
  input?: unknown;
  signal?: AbortSignal;
  onResult?: (result: unknown) => void;
}

function start(args: string[], { input, signal, onResult }: Invocation = {}) {
  const file = driverPath();
  if (file === undefined || !fs.existsSync(file)) {
    throw new Error(
      checkout !== undefined
        ? `${file} is missing; build it with "make driver".`
        : t("driver.missing"),
    );
  }
  const child = spawn(file, args, {
    stdio: ["pipe", "pipe", "pipe"],
    windowsHide: true,
  });
  let stopped = false;
  const stop = () => {
    stopped = true;
    child.stdin.end();
  };
  child.stdin.on("error", () => {});
  if (input !== undefined) {
    child.stdin.write(`${JSON.stringify(input)}\n`);
  }
  if (signal?.aborted) {
    stop();
  } else {
    signal?.addEventListener("abort", stop, { once: true });
  }
  let logs = "";
  child.stderr.setEncoding("utf8").on("data", (chunk) => {
    logs = (logs + chunk).slice(-crashLogLimit);
  });
  let last: Line | undefined;
  const { promise: first, resolve: firstLine } = Promise.withResolvers<
    Line | undefined
  >();
  readline.createInterface({ input: child.stdout }).on("line", (line) => {
    let parsed: Line;
    try {
      parsed = JSON.parse(line);
    } catch {
      parsed = { error: { message: line } };
    }
    last = parsed;
    firstLine(parsed);
    if ("result" in parsed) {
      onResult?.(parsed.result);
    }
  });
  const exited = new Promise<unknown>((resolve, reject) => {
    child.once("error", reject);
    child.once("close", (code, signalName) => {
      signal?.removeEventListener("abort", stop);
      child.stdin.end();
      firstLine(undefined);
      if (last !== undefined && "error" in last) {
        reject(new DriverError(last.error));
      } else if (code === 0 || stopped) {
        resolve(last?.result);
      } else {
        reject(
          new Error(
            `swipt-driver exited with ${code ?? signalName}${logs.trim() === "" ? "" : `:\n${logs.trim()}`}`,
          ),
        );
      }
    });
  });
  exited.catch(() => {});
  return { first, exited, stop, stderr: child.stderr };
}

const driver = <Result = void>(args: string[], options?: Invocation) =>
  start(args, options).exited as Promise<Result>;

export interface Device {
  platform?: "ios";
  name: string;
  udid: string;
  paired: boolean;
  virtual: boolean;
}

export interface Application {
  bundleIdentifier: string;
  name: string;
  version: string;
  bundleVersion: string;
}

export interface Profile {
  name: string;
  uuid: string;
  teamIdentifier: string;
  creationDate: string;
  expirationDate: string;
}

interface Serving {
  device: string;
  udid: string;
  api: string;
  mcp: string;
  network?: string;
}

const onDevice = <Result = void>(
  device: Device,
  command: string,
  args: string[] = [],
  options?: Invocation,
) => driver<Result>(["device", command, "-d", device.udid, ...args], options);

export const randomToken = () => crypto.randomBytes(16).toString("hex");

export function serve(
  udid: string,
  {
    passcode,
    token = "",
    localNetwork = false,
    signal,
  }: {
    passcode?: Passcode;
    token?: string;
    localNetwork?: boolean;
    signal: AbortSignal;
  },
) {
  const running = start(
    [
      "-d",
      udid,
      "--disk-image",
      diskImage(),
      "--secrets-stdin",
      ...(passcode ? ["--passcode-type", passcode.type] : []),
      ...(localNetwork ? ["--local-network"] : []),
    ],
    { input: { passcode: passcode?.passcode, token }, signal },
  );
  return {
    serving: running.first.then(async (line) => {
      if (line === undefined || !("result" in line)) {
        await running.exited;
        signal.throwIfAborted();
        throw new Error("swipt-driver stopped before serving");
      }
      const serving = line.result as Serving;
      const local = new URL(serving.api);
      local.hostname = "127.0.0.1";
      return { ...serving, local: { url: local.origin, token } };
    }),
    stderr: running.stderr,
    finished: () => running.exited,
    async stop() {
      running.stop();
      await running.exited.catch(() => {});
    },
  };
}

const autoSelectGrace = 50;

const deviceLine = (device: Device) => `  ${device.name}  ${device.udid}`;

const deviceChoice = (device: Device): Choice<Device> => ({
  key: device.udid,
  name: `${device.name}  ${device.udid}`,
  short: device.name,
  value: device,
});

export interface DeviceFilter {
  label: string;
  empty: string;
  match: (device: Device, signal: AbortSignal) => Promise<boolean> | boolean;
}

interface DeviceQuery {
  required?: boolean;
  virtual?: boolean;
  filter?: DeviceFilter;
}

async function findDevice(
  context: PromptContext,
  { required = true, virtual = true, filter }: DeviceQuery,
) {
  const given = context.options.device;
  const search = new AbortController();
  const signal = AbortSignal.any([context.signal, search.signal]);
  if (given !== undefined || !interactive(context)) {
    const devices: Device[] = [];
    try {
      await step(
        t("driver.lookingForDevices"),
        async () => {
          await driver(["device", "list"], {
            signal,
            onResult(result) {
              const raw = result as Device;
              if (!virtual && raw.virtual) {
                return;
              }
              const device = { ...raw, name: raw.name || raw.udid };
              devices.push(device);
              if (given !== undefined && sameName(device.udid, given)) {
                search.abort();
              }
            },
          });
          context.signal.throwIfAborted();
        },
        { transient: true },
      );
    } finally {
      search.abort();
    }
    const exact = given
      ? devices.find((device) => sameName(device.udid, given))
      : undefined;
    if (exact !== undefined) {
      return exact;
    }
    const matches = given
      ? devices.filter((device) => sameName(label(device.name), label(given)))
      : devices;
    if ((given || !required) && matches.length === 1) {
      return matches[0];
    }
    if (devices.length === 0) {
      throw new Error(t("driver.noDevice"));
    }
    const reason = !given
      ? t("driver.chooseDeviceHint")
      : matches.length === 0
        ? t("driver.nameNotFound", { name: given })
        : t("driver.ambiguousName", {
            name: given,
          });
    throw new Error(
      `${t("driver.connectedDevices", { reason })}\n${devices.map(deviceLine).join("\n")}`,
    );
  }

  const devices: Device[] = [];
  const choices: Choice<Device>[] = [];
  const listeners = new Set<() => void>();
  let listing = true;
  let pending = 0;
  let failure: unknown;
  const notify = () => {
    for (const listener of listeners) {
      listener();
    }
  };
  const waitFor = (ready: () => boolean) =>
    new Promise<void>((resolve, reject) => {
      const cleanup = () => {
        listeners.delete(check);
        context.signal.removeEventListener("abort", check);
      };
      const check = () => {
        if (context.signal.aborted) {
          cleanup();
          reject(context.signal.reason);
        } else if (failure !== undefined && choices.length === 0) {
          cleanup();
          reject(failure);
        } else if (ready()) {
          cleanup();
          resolve();
        }
      };
      listeners.add(check);
      context.signal.addEventListener("abort", check, { once: true });
      check();
    });

  driver(["device", "list"], {
    signal,
    onResult(result) {
      const raw = result as Device;
      if (!virtual && raw.virtual) {
        return;
      }
      const device = { ...raw, name: raw.name || raw.udid };
      devices.push(device);
      if (filter === undefined) {
        choices.push(deviceChoice(device));
        notify();
        return;
      }
      pending++;
      notify();
      Promise.resolve(filter.match(device, signal))
        .catch(() => !signal.aborted)
        .then((matched) => {
          pending--;
          if (!signal.aborted && matched) {
            choices.push(deviceChoice(device));
          }
          notify();
        });
    },
  }).then(
    () => {
      listing = false;
      notify();
    },
    (error) => {
      listing = false;
      if (!search.signal.aborted) {
        failure = error;
      }
      notify();
    },
  );

  const settleAutoSelect = async () => {
    if (required || choices.length !== 1 || (!listing && pending === 0)) {
      return;
    }
    let elapsed = false;
    const timer = setTimeout(() => {
      elapsed = true;
      notify();
    }, autoSelectGrace);
    try {
      await waitFor(
        () => elapsed || choices.length > 1 || (!listing && pending === 0),
      );
    } finally {
      clearTimeout(timer);
    }
  };

  try {
    await step(
      t("driver.lookingForDevices"),
      async () => {
        await waitFor(() => choices.length > 0 || !listing);
        await settleAutoSelect();
      },
      { transient: true },
    );
    if (choices.length === 0 && pending > 0 && filter !== undefined) {
      await step(
        filter.label,
        async () => {
          await waitFor(() => choices.length > 0 || pending === 0);
          await settleAutoSelect();
        },
        { transient: true },
      );
    }
    if (choices.length === 0) {
      throw new Error(
        devices.length === 0 || filter === undefined
          ? t("driver.noDevice")
          : filter.empty,
      );
    }
    if (!required && !listing && pending === 0 && choices.length === 1) {
      return choices[0].value;
    }
    return await selectStream(context, t("driver.chooseDevice"), {
      current: () => ({
        choices: [...choices],
        loading: listing
          ? t("driver.lookingForDevices")
          : pending > 0
            ? filter?.label
            : undefined,
        autoSelect: !required,
      }),
      subscribe: (listener) => {
        listeners.add(listener);
        return () => listeners.delete(listener);
      },
    });
  } finally {
    search.abort();
  }
}

export async function listIOSDevices({
  virtual = true,
  signal,
  onDevice,
}: {
  virtual?: boolean;
  signal: AbortSignal;
  onDevice: (device: Device & { platform: "ios" }) => void;
}) {
  await driver(["device", "list"], {
    signal,
    onResult(result) {
      const raw = result as Device;
      if (!virtual && raw.virtual) {
        return;
      }
      onDevice({ ...raw, platform: "ios", name: raw.name || raw.udid });
    },
  });
}

export async function trustIOSDevice(
  device: Device & { platform: "ios" },
  signal: AbortSignal,
) {
  if (!device.paired) {
    await step(
      device.virtual
        ? t("driver.pairing", { device: device.name })
        : t("driver.trustPrompt", { device: device.name }),
      () => onDevice(device, "trust", [], { signal }),
      { transient: device.virtual },
    );
  }
  return { ...device, paired: true };
}

export async function trustedDevice(
  context: PromptContext,
  query: DeviceQuery = {},
) {
  const device = await findDevice(context, query);
  if (!device.paired) {
    await step(
      device.virtual
        ? t("driver.pairing", { device: device.name })
        : t("driver.trustPrompt", { device: device.name }),
      () => onDevice(device, "trust", [], { signal: context.signal }),
      { transient: device.virtual },
    );
  }
  return device;
}

export const apps = (device: Device, signal?: AbortSignal) =>
  onDevice<Application[]>(device, "apps", [], { signal });

export const appRunning = (device: Device, id: string) =>
  onDevice<boolean>(device, "running", [id]);

export const installApp = (device: Device, app: string, id: string) =>
  onDevice(device, "install", [app, id]);

export const uninstallApp = (device: Device, id: string) =>
  onDevice(device, "uninstall", [id]);

export const launchApp = (device: Device, id: string, args: string[] = []) =>
  onDevice(device, "launch", [id, "--", ...args]);

export const openSettings = (device: Device, url: string) =>
  onDevice(device, "launch", ["--payload-url", url, "com.apple.Preferences"]);

export const terminateApp = (device: Device, id: string) =>
  onDevice(device, "terminate", [id]);

export const configureVirtual = (device: Device, id: string, name: string) =>
  onDevice(device, "configure", [id, name]);

export const pairApp = (device: Device, id: string, file: string) =>
  onDevice(device, "pair", [id, file]);

export const containerHasFile = (device: Device, id: string, file: string) =>
  onDevice<boolean>(device, "has", [id, file]);

export const containerSQL = (
  device: Device,
  id: string,
  file: string,
  statements: string,
  { query = false } = {},
) =>
  onDevice<Record<string, unknown>[]>(
    device,
    "sqlite",
    [id, file, ...(query ? ["--query"] : [])],
    { input: statements },
  );

export const provisioningProfiles = (device: Device) =>
  onDevice<Profile[]>(device, "profiles");

export const mountDiskImage = (device: Device) =>
  onDevice(device, "mount", ["--disk-image", diskImage()]);

export async function waitForDevice(device: Device, signal: AbortSignal) {
  await onDevice(device, "wait", [], { signal });
  signal.throwIfAborted();
}
