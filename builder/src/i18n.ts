import { execFileSync } from "node:child_process";
import fs from "node:fs";

const locales = new URL(
  fs.existsSync(new URL("./locales/", import.meta.url))
    ? "./locales/"
    : "../../cli/locales/",
  import.meta.url,
);

const languages = new Set(fs.readdirSync(locales));

function environmentLanguages(variables: NodeJS.ProcessEnv) {
  const locale = variables.LC_ALL || variables.LC_MESSAGES || variables.LANG;
  if (!locale) {
    return undefined;
  }
  if (/^(?:C|POSIX)(?:[.@]|$)/.test(locale)) {
    return [];
  }
  return [...(variables.LANGUAGE ?? "").split(":"), locale].filter(Boolean);
}

function appleLanguages() {
  try {
    return (
      execFileSync("defaults", ["read", "-g", "AppleLanguages"], {
        encoding: "utf8",
        stdio: ["ignore", "pipe", "ignore"],
      }).match(/[A-Za-z][\w-]*/g) ?? []
    );
  } catch {
    return [];
  }
}

function registryValue(key: string, name: string) {
  let output;
  try {
    output = execFileSync("reg", ["query", key, "/v", name], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
  } catch {
    return undefined;
  }
  return /^\s+\S+\s+REG_MULTI_SZ\s+(.*?)\s*$/m.exec(output)?.[1].split("\\0");
}

function* windowsLanguages() {
  yield* registryValue(
    "HKEY_CURRENT_USER\\Control Panel\\Desktop",
    "PreferredUILanguages",
  ) ??
    registryValue(
      "HKEY_LOCAL_MACHINE\\SYSTEM\\CurrentControlSet\\Control\\MUI\\Settings",
      "PreferredUILanguages",
    ) ??
    [];
  yield* registryValue(
    "HKEY_CURRENT_USER\\Control Panel\\International\\User Profile",
    "Languages",
  ) ?? [];
}

function systemLanguages(): Iterable<string> {
  switch (process.platform) {
    case "win32":
      return windowsLanguages();
    case "darwin":
      return appleLanguages();
    default:
      return [];
  }
}

function supportedLanguage(tag: string) {
  let locale;
  try {
    locale = new Intl.Locale(tag).maximize();
  } catch {
    return undefined;
  }
  const { language, script, region } = locale;
  const variants: Record<string, string> = {
    es: region === "ES" ? "es" : "es-419",
    no: "nb",
    pt: "pt-PT",
  };
  return [
    `${language}-${region}`,
    `${language}-${script}`,
    variants[language],
    language,
  ].find((candidate) => languages.has(candidate));
}

export const language =
  Iterator.from(environmentLanguages(process.env) ?? systemLanguages())
    .map((tag) => supportedLanguage(tag.split(/[.@]/)[0].replaceAll("_", "-")))
    .find(Boolean) ?? "en";

type TranslationNode = string | { readonly [key: string]: TranslationNode };

const loadTable = (code: string): TranslationNode =>
  JSON.parse(
    fs.readFileSync(new URL(`${code}/translation.json`, locales), "utf8"),
  );

const primaryTable = loadTable(language);
const fallbackTable = language === "en" ? primaryTable : loadTable("en");

function lookup(table: TranslationNode, key: string): string | undefined {
  let current: TranslationNode | undefined = table;
  for (const part of key.split(".")) {
    if (typeof current !== "object" || current === null) {
      return undefined;
    }
    current = current[part];
  }
  return typeof current === "string" ? current : undefined;
}

export function t(key: string, values?: Record<string, unknown>): string {
  const template =
    lookup(primaryTable, key) ?? lookup(fallbackTable, key) ?? key;
  if (!values) {
    return template;
  }
  return template.replace(/\{\{(\w+)\}\}/g, (match, name: string) =>
    Object.hasOwn(values, name) && values[name] !== undefined
      ? String(values[name])
      : match,
  );
}
