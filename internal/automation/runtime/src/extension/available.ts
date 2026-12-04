import type { AvailabilityRequirement } from "@swipt/api";
import { apiLevel } from "@swipt/api/package.json";

import {
  compareVersion,
  parseVersion,
  versionAtLeast,
} from "../../../../../builder/src/version";
import { native } from "./native";
import { system } from "./system";

interface Range {
  readonly minimum: readonly number[];
  readonly below?: readonly number[];
}

interface ParsedRequirement {
  readonly apiLevel?: number;
  readonly iOS?: Range;
  readonly jailbroken: boolean;
  readonly android?: Range;
}

const isPlainObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

const shown = (value: unknown) =>
  typeof value === "string" ? JSON.stringify(value) : String(value);

const parseSDK = (value: unknown): number[] | undefined =>
  typeof value === "number" && Number.isInteger(value) && value >= 1
    ? [value]
    : undefined;

const parseRange = (
  name: string,
  value: unknown,
  parse: (part: unknown) => number[] | undefined,
  expected: string,
): Range => {
  if (value === true) {
    return { minimum: [] };
  }
  if (!isPlainObject(value)) {
    const minimum =
      typeof value === "number" || typeof value === "string"
        ? parse(value)
        : undefined;
    if (minimum === undefined) {
      throw new TypeError(
        `${name} must be true, ${expected}, or { minimum?, below? }; got ${shown(value)}`,
      );
    }
    return { minimum };
  }
  let minimum: number[] | undefined;
  let below: number[] | undefined;
  for (const [key, bound] of Object.entries(value)) {
    if (bound === undefined) {
      continue;
    }
    if (key !== "minimum" && key !== "below") {
      throw new TypeError(
        `unknown ${name} bound ${JSON.stringify(key)}; the bounds are minimum, below`,
      );
    }
    const parsed =
      typeof bound === "number" || typeof bound === "string"
        ? parse(bound)
        : undefined;
    if (parsed === undefined) {
      throw new TypeError(
        `${name}.${key} must be ${expected}; got ${shown(bound)}`,
      );
    }
    if (key === "minimum") {
      minimum = parsed;
    } else {
      below = parsed;
    }
  }
  if (minimum === undefined && below === undefined) {
    throw new TypeError(`${name} must specify minimum or below`);
  }
  if (below !== undefined && compareVersion(below, []) <= 0) {
    throw new RangeError(`${name}.below must be greater than 0`);
  }
  if (
    minimum !== undefined &&
    below !== undefined &&
    versionAtLeast(minimum, below)
  ) {
    throw new RangeError(
      `${name}.below (${below.join(".")}) must be greater than minimum (${minimum.join(".")})`,
    );
  }
  return { minimum: minimum ?? [], below };
};

const parseRequirement = (raw: unknown): ParsedRequirement => {
  if (!isPlainObject(raw)) {
    throw new TypeError("the requirement must be an object");
  }
  let level: number | undefined;
  let iOS: Range | undefined;
  let jailbroken = false;
  let android: Range | undefined;
  for (const [name, value] of Object.entries(raw)) {
    if (value === undefined) {
      continue;
    }
    switch (name) {
      case "apiLevel":
        if (
          typeof value !== "number" ||
          !Number.isInteger(value) ||
          value < 1
        ) {
          throw new TypeError(
            `the API level must be a positive integer; got ${shown(value)}`,
          );
        }
        level = value;
        break;
      case "iOS":
        iOS = parseRange(name, value, parseVersion, "a non-negative version");
        break;
      case "jailbroken":
        if (value !== true) {
          throw new TypeError(`jailbroken must be true; got ${shown(value)}`);
        }
        jailbroken = true;
        break;
      case "android":
        android = parseRange(name, value, parseSDK, "a positive SDK level");
        break;
      default:
        throw new TypeError(
          `unknown requirement ${JSON.stringify(name)}; the requirements are apiLevel, iOS, jailbroken, android`,
        );
    }
  }
  return { apiLevel: level, iOS, jailbroken, android };
};

const inRange = (version: readonly number[], range: Range) =>
  versionAtLeast(version, range.minimum) &&
  (range.below === undefined || !versionAtLeast(version, range.below));

export function available(
  ...requirements: [AvailabilityRequirement, ...AvailabilityRequirement[]]
): boolean {
  if (requirements.length === 0) {
    throw new TypeError("at least one requirement is needed");
  }
  const parsed = requirements.map(parseRequirement);
  let environment: ReturnType<typeof native.environment> | undefined;
  let osVersion: number[] | undefined;
  const current = () => {
    environment ??= native.environment();
    osVersion ??= environment.osVersion.split(".").map(Number);
    return { environment, osVersion };
  };
  return parsed.some((item) => {
    if (item.apiLevel !== undefined && apiLevel < item.apiLevel) {
      return false;
    }
    const hasIOS = item.iOS !== undefined || item.jailbroken;
    const hasAndroid = item.android !== undefined;
    if (!hasIOS && !hasAndroid) {
      return true;
    }
    if ((system as string) === "iOS") {
      if (!hasIOS) {
        return false;
      }
      const { environment: env, osVersion: ver } = current();
      return (
        (!item.jailbroken || Boolean(env.jailbroken)) &&
        (item.iOS === undefined || inRange(ver, item.iOS))
      );
    }
    return hasAndroid && inRange(current().osVersion, item.android!);
  });
}
