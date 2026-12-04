export const parseVersion = (value: unknown): number[] | undefined => {
  const text = typeof value === "number" ? String(value) : value;
  return typeof text === "string" && /^\d+(?:\.\d+){0,2}$/.test(text)
    ? text.split(".").map(Number)
    : undefined;
};

export const compareVersion = (
  a: readonly number[],
  b: readonly number[],
): number => {
  const length = Math.max(a.length, b.length);
  for (let index = 0; index < length; index++) {
    const diff = (a[index] ?? 0) - (b[index] ?? 0);
    if (diff !== 0) {
      return diff;
    }
  }
  return 0;
};

export const versionAtLeast = (
  version: readonly number[],
  minimum: readonly number[],
): boolean => compareVersion(version, minimum) >= 0;
