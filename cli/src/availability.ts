import fs from "node:fs";
import path from "node:path";

import type { Metafile } from "esbuild";
import {
  type ClassLikeDeclaration,
  type ExportDeclaration,
  type Expression,
  type FunctionLikeDeclaration,
  type Identifier,
  type ImportDeclaration,
  type JSDocTag,
  type ModifiersBase,
  type Node,
  NodeFlags,
  type ObjectLiteralElementLike,
  type PropertyAssignment,
  type PropertyDeclaration,
  type SourceFile,
  type Statement,
  type StringLiteralLikeNode,
  SyntaxKind,
  type VariableDeclaration,
} from "typescript/unstable/ast";
import {
  isAccessorDeclaration,
  isArrowFunction,
  isBinaryExpression,
  isBindingElement,
  isBlock,
  isBreakOrContinueStatement,
  isCallExpression,
  isCallOrNewExpression,
  isCaseClause,
  isClassDeclaration,
  isClassLikeDeclaration,
  isComputedPropertyName,
  isConditionalExpression,
  isConstructorDeclaration,
  isDefaultClause,
  isElementAccessExpression,
  isExportDeclaration,
  isExpressionWithTypeArguments,
  isFunctionDeclaration,
  isFunctionLikeDeclaration,
  isHeritageClause,
  isIdentifier,
  isIfStatement,
  isImportDeclaration,
  isInterfaceDeclaration,
  isJSDoc,
  isJsxAttribute,
  isJsxAttributes,
  isJsxSpreadAttribute,
  isMethodDeclaration,
  isMethodSignatureDeclaration,
  isModuleBlock,
  isNamedExports,
  isNumericLiteral,
  isNumericOrStringLikeLiteral,
  isObjectBindingPattern,
  isObjectLiteralExpression,
  isParenthesizedExpression,
  isPrefixUnaryExpression,
  isPropertyAccessExpression,
  isPropertyAssignment,
  isPropertyDeclaration,
  isReturnStatement,
  isShorthandPropertyAssignment,
  isSourceFile,
  isSpreadAssignment,
  isStringLiteralLikeNode,
  isThrowStatement,
  isTypeNode,
  isVariableDeclaration,
} from "typescript/unstable/ast/is";
import {
  API,
  SymbolFlags,
  type Checker as TypeScriptChecker,
  type Project as TypeScriptProject,
  type Symbol as TypeScriptSymbol,
  type Type,
} from "typescript/unstable/async";

import { language, t } from "./i18n";
import { type OS, type Platform, systems } from "./platform";
import type { Build, Project } from "./project";
import { compareVersion, parseVersion, versionAtLeast } from "./version";

export interface Range {
  readonly min: readonly number[];
  readonly below?: readonly number[];
}

export interface Clause {
  readonly apiLevel?: Range;
  readonly os?: OS;
  readonly version?: Range;
  readonly jailbroken?: boolean;
}

export type ClauseSet = readonly Clause[];

export const universe: ClauseSet = [{}];
export const emptySet: ClauseSet = [];

const isUnconstrained = (clause: Clause) =>
  clause.apiLevel === undefined &&
  clause.os === undefined &&
  clause.version === undefined &&
  clause.jailbroken === undefined;

const isUniverse = (clauses: ClauseSet) =>
  clauses.length === 1 && isUnconstrained(clauses[0]);

const rangeEqual = (a: Range | undefined, b: Range | undefined) =>
  a === b ||
  (a !== undefined &&
    b !== undefined &&
    compareVersion(a.min, b.min) === 0 &&
    ((a.below === undefined && b.below === undefined) ||
      (a.below !== undefined &&
        b.below !== undefined &&
        compareVersion(a.below, b.below) === 0)));

const rangeSubset = (narrower: Range, broader: Range) =>
  compareVersion(narrower.min, broader.min) >= 0 &&
  (broader.below === undefined ||
    (narrower.below !== undefined &&
      compareVersion(narrower.below, broader.below) <= 0));

const intersectRange = (
  a: Range | undefined,
  b: Range | undefined,
): Range | null | undefined => {
  if (a === undefined) {
    return b;
  }
  if (b === undefined) {
    return a;
  }
  const min = compareVersion(a.min, b.min) >= 0 ? a.min : b.min;
  const below =
    a.below === undefined
      ? b.below
      : b.below === undefined
        ? a.below
        : compareVersion(a.below, b.below) <= 0
          ? a.below
          : b.below;
  if (below !== undefined && versionAtLeast(min, below)) {
    return null;
  }
  return min.length === 0 && below === undefined ? undefined : { min, below };
};

const clauseSubsumes = (broader: Clause, narrower: Clause) =>
  (broader.apiLevel === undefined ||
    (narrower.apiLevel !== undefined &&
      rangeSubset(narrower.apiLevel, broader.apiLevel))) &&
  (broader.os === undefined || narrower.os === broader.os) &&
  (broader.version === undefined ||
    (narrower.version !== undefined &&
      rangeSubset(narrower.version, broader.version))) &&
  (broader.jailbroken === undefined ||
    narrower.jailbroken === broader.jailbroken);

const tryCoalesce = (a: Clause, b: Clause): Clause | undefined => {
  if (
    !rangeEqual(a.apiLevel, b.apiLevel) ||
    a.os !== b.os ||
    a.os === undefined
  ) {
    return undefined;
  }
  if (
    rangeEqual(a.version, b.version) &&
    a.jailbroken !== undefined &&
    b.jailbroken !== undefined &&
    a.jailbroken !== b.jailbroken
  ) {
    return { apiLevel: a.apiLevel, os: a.os, version: a.version };
  }
  if (a.jailbroken !== b.jailbroken) {
    return undefined;
  }
  const va = a.version ?? { min: [] };
  const vb = b.version ?? { min: [] };
  const aTouchesB =
    va.below === undefined || compareVersion(vb.min, va.below) <= 0;
  const bTouchesA =
    vb.below === undefined || compareVersion(va.min, vb.below) <= 0;
  if (!aTouchesB || !bTouchesA) {
    return undefined;
  }
  const min = compareVersion(va.min, vb.min) <= 0 ? va.min : vb.min;
  const below =
    va.below === undefined || vb.below === undefined
      ? undefined
      : compareVersion(va.below, vb.below) >= 0
        ? va.below
        : vb.below;
  return {
    apiLevel: a.apiLevel,
    os: a.os,
    version:
      min.length === 0 && below === undefined ? undefined : { min, below },
    jailbroken: a.jailbroken,
  };
};

const normalizeSet = (clauses: readonly Clause[]): ClauseSet => {
  const out: Clause[] = [];
  for (let candidate of clauses) {
    if (isUnconstrained(candidate)) {
      return universe;
    }
    let absorbed = false;
    for (let index = 0; index < out.length; index++) {
      const existing = out[index];
      if (clauseSubsumes(existing, candidate)) {
        absorbed = true;
        break;
      }
      if (clauseSubsumes(candidate, existing)) {
        out.splice(index, 1);
        index -= 1;
        continue;
      }
      const merged = tryCoalesce(existing, candidate);
      if (merged !== undefined) {
        out.splice(index, 1);
        candidate = merged;
        index = -1;
      }
    }
    if (!absorbed) {
      out.push(candidate);
    }
  }
  return out;
};

const intersectClause = (a: Clause, b: Clause): Clause | undefined => {
  const apiLevel = intersectRange(a.apiLevel, b.apiLevel);
  if (apiLevel === null) {
    return undefined;
  }
  if (a.os !== undefined && b.os !== undefined && a.os !== b.os) {
    return undefined;
  }
  const os = a.os ?? b.os;
  const version = intersectRange(a.version, b.version);
  if (version === null) {
    return undefined;
  }
  if (
    a.jailbroken !== undefined &&
    b.jailbroken !== undefined &&
    a.jailbroken !== b.jailbroken
  ) {
    return undefined;
  }
  return {
    apiLevel,
    os,
    version,
    jailbroken: a.jailbroken ?? b.jailbroken,
  };
};

export const both = (a: ClauseSet, b: ClauseSet): ClauseSet => {
  if (a.length === 0 || b.length === 0) {
    return emptySet;
  }
  if (isUniverse(a)) {
    return b;
  }
  if (isUniverse(b)) {
    return a;
  }
  const combined: Clause[] = [];
  for (const left of a) {
    for (const right of b) {
      const merged = intersectClause(left, right);
      if (merged !== undefined) {
        combined.push(merged);
      }
    }
  }
  return normalizeSet(combined);
};

export const either = (a: ClauseSet, b: ClauseSet): ClauseSet =>
  a.length === 0
    ? b
    : b.length === 0
      ? a
      : isUniverse(a) || isUniverse(b)
        ? universe
        : normalizeSet([...a, ...b]);

const negateClause = (clause: Clause): ClauseSet => {
  const out: Clause[] = [];
  if (clause.apiLevel !== undefined) {
    if (compareVersion(clause.apiLevel.min, []) > 0) {
      out.push({ apiLevel: { min: [], below: clause.apiLevel.min } });
    }
    if (clause.apiLevel.below !== undefined) {
      out.push({ apiLevel: { min: clause.apiLevel.below } });
    }
  }
  if (clause.os !== undefined) {
    out.push({ os: clause.os === "ios" ? "android" : "ios" });
    if (clause.version !== undefined) {
      if (compareVersion(clause.version.min, []) > 0) {
        out.push({
          os: clause.os,
          version: { min: [], below: clause.version.min },
        });
      }
      if (clause.version.below !== undefined) {
        out.push({ os: clause.os, version: { min: clause.version.below } });
      }
    }
    if (clause.jailbroken !== undefined) {
      out.push({ os: clause.os, jailbroken: !clause.jailbroken });
    }
  }
  return normalizeSet(out);
};

export const negate = (clauses: ClauseSet): ClauseSet => {
  let current = universe;
  for (const clause of clauses) {
    current = both(current, negateClause(clause));
    if (current.length === 0) {
      break;
    }
  }
  return current;
};

export const subtract = (from: ClauseSet, covered: ClauseSet): ClauseSet => {
  let remaining = from;
  for (const clause of covered) {
    remaining = both(remaining, negateClause(clause));
    if (remaining.length === 0) {
      break;
    }
  }
  return remaining;
};

export const clausesOfPlatform = (
  minimumAPILevel: number,
  platform: Platform,
): ClauseSet => {
  const apiLevel: Range = { min: [minimumAPILevel] };
  if (platform.os === "ios") {
    return normalizeSet(
      platform.conditions.map((condition) => ({
        apiLevel,
        os: "ios",
        version: {
          min: condition.minimumVersion,
          below: condition.belowVersion,
        },
        jailbroken: condition.jailbroken,
      })),
    );
  }
  return normalizeSet(
    platform.conditions.map((condition) => ({
      apiLevel,
      os: "android",
      version: {
        min: [condition.minimumSDK],
        below:
          condition.belowSDK === undefined ? undefined : [condition.belowSDK],
      },
    })),
  );
};

type EntryKind = "apiLevel" | "iOS" | "jailbroken" | "android";

const parsePositiveInteger = (text: string): number | undefined =>
  /^[1-9]\d*$/.test(text) ? Number(text) : undefined;

const parseRangeSpec = (
  text: string,
  parseBound: (part: string) => number[] | undefined,
): Range | undefined => {
  if (text === "") {
    return { min: [] };
  }
  const separator = text.indexOf("..<");
  if (separator < 0) {
    const min = parseBound(text);
    return min === undefined ? undefined : { min };
  }
  const left = text.slice(0, separator);
  const right = text.slice(separator + 3);
  if (right === "" || right.includes("..<")) {
    return undefined;
  }
  const min = left === "" ? [] : parseBound(left);
  const below = parseBound(right);
  if (
    min === undefined ||
    below === undefined ||
    compareVersion(below, []) <= 0 ||
    versionAtLeast(min, below)
  ) {
    return undefined;
  }
  return { min, below };
};

interface Annotation {
  readonly clause?: Clause;
  readonly invalid?: string;
  readonly repeated?: EntryKind;
}

function parseAnnotation(text: string): Annotation {
  const seen = new Set<EntryKind>();
  let apiLevel: Range | undefined;
  let os: OS | undefined;
  let version: Range | undefined;
  let jailbroken: true | undefined;
  for (const entry of text.split(",").map((part) => part.trim())) {
    const [kind = "", value = "", ...rest] = entry.split(/\s+/);
    if (rest.length > 0) {
      return { invalid: entry };
    }
    if (kind === "apiLevel") {
      const level = parsePositiveInteger(value);
      if (level === undefined) {
        return { invalid: entry };
      }
      if (seen.has("apiLevel")) {
        return { repeated: "apiLevel" };
      }
      seen.add("apiLevel");
      apiLevel = { min: [level] };
      continue;
    }
    if (kind === "iOS") {
      if (os === "android") {
        return { invalid: entry };
      }
      const parsed = parseRangeSpec(value, parseVersion);
      if (parsed === undefined) {
        return { invalid: entry };
      }
      if (seen.has("iOS")) {
        return { repeated: "iOS" };
      }
      seen.add("iOS");
      os = "ios";
      version =
        parsed.min.length === 0 && parsed.below === undefined
          ? undefined
          : parsed;
      continue;
    }
    if (kind === "jailbroken") {
      if (value !== "" || os === "android") {
        return { invalid: entry };
      }
      if (seen.has("jailbroken")) {
        return { repeated: "jailbroken" };
      }
      seen.add("jailbroken");
      os = "ios";
      jailbroken = true;
      continue;
    }
    if (kind === "android") {
      if (os === "ios") {
        return { invalid: entry };
      }
      const parsed = parseRangeSpec(value, (part) => {
        const sdk = parsePositiveInteger(part);
        return sdk === undefined ? undefined : [sdk];
      });
      if (
        parsed === undefined ||
        (parsed.below !== undefined && compareVersion(parsed.below, [2]) < 0)
      ) {
        return { invalid: entry };
      }
      if (seen.has("android")) {
        return { repeated: "android" };
      }
      seen.add("android");
      os = "android";
      version =
        parsed.min.length === 0 && parsed.below === undefined
          ? undefined
          : parsed;
      continue;
    }
    return { invalid: entry };
  }
  return { clause: { apiLevel, os, version, jailbroken } };
}

const conjunctions = new Intl.ListFormat(language, { type: "conjunction" });
const disjunctions = new Intl.ListFormat(language, { type: "disjunction" });

const formatRange = (prefix: string, range: Range | undefined) => {
  if (
    range === undefined ||
    (range.min.length === 0 && range.below === undefined)
  ) {
    return "";
  }
  const min = range.min.length === 0 ? "" : range.min.join(".");
  if (range.below === undefined) {
    return `${prefix} ${min}`;
  }
  return `${prefix} ${min}..<${range.below.join(".")}`;
};

const describePlatform = (clause: Clause): string | undefined => {
  if (clause.os === "ios") {
    const version = formatRange("iOS", clause.version) || "iOS";
    return clause.jailbroken
      ? t("availability.jailbroken", { ios: version })
      : version;
  }
  if (clause.os === "android") {
    return formatRange("Android SDK", clause.version) || "Android";
  }
  return undefined;
};

const describeNeeded = (proven: ClauseSet, relevant: ClauseSet) => {
  const descriptions: string[] = [];
  const unmetFields = new Set<string>();
  for (const clause of relevant) {
    const parts: string[] = [];
    if (
      clause.apiLevel !== undefined &&
      subtract(proven, [{ apiLevel: clause.apiLevel }]).length > 0
    ) {
      parts.push(
        t("availability.apiLevel", { level: clause.apiLevel.min.join(".") }),
      );
      unmetFields.add('"swiplet.minimumAPILevel"');
    }
    const platformOnly: Clause = {
      os: clause.os,
      version: clause.version,
      jailbroken: clause.jailbroken,
    };
    if (
      !isUnconstrained(platformOnly) &&
      subtract(proven, [platformOnly]).length > 0
    ) {
      const text = describePlatform(platformOnly);
      if (text !== undefined) {
        parts.push(text);
      }
      if (clause.os !== undefined) {
        unmetFields.add(`"swiplet.platforms.${clause.os}"`);
      }
    }
    if (parts.length === 0) {
      if (clause.apiLevel !== undefined) {
        parts.push(
          t("availability.apiLevel", { level: clause.apiLevel.min.join(".") }),
        );
        unmetFields.add('"swiplet.minimumAPILevel"');
      }
      const text = describePlatform(platformOnly);
      if (text !== undefined) {
        parts.push(text);
        if (clause.os !== undefined) {
          unmetFields.add(`"swiplet.platforms.${clause.os}"`);
        }
      }
    }
    const formatted = conjunctions.format(parts);
    if (formatted !== "" && !descriptions.includes(formatted)) {
      descriptions.push(formatted);
    }
  }
  const fieldsList = [...unmetFields];
  return {
    requirement: disjunctions.format(descriptions),
    fields: (descriptions.length > 1 ? disjunctions : conjunctions).format(
      fieldsList,
    ),
  };
};

interface Guard {
  readonly clauses: ClauseSet;
  readonly certain: boolean;
}

type Shortfall = {
  readonly location: string;
  readonly name: string;
  readonly requirement: string;
  readonly fields: string;
};

const tagText = (tag: JSDocTag) =>
  (tag.comment ?? []).map((part) => part.text).join("");

const annotationTags = (node: Node) =>
  (node.jsDoc ?? [])
    .filter(isJSDoc)
    .flatMap((comment) =>
      (comment.tags ?? []).filter((tag) => tag.tagName.text === "available"),
    );

const exits = (statement: Statement): boolean => {
  if (
    isReturnStatement(statement) ||
    isThrowStatement(statement) ||
    isBreakOrContinueStatement(statement)
  ) {
    return true;
  }
  const last = isBlock(statement) ? statement.statements.at(-1) : undefined;
  return last !== undefined && exits(last);
};

const hasModifier = (node: ModifiersBase, kind: SyntaxKind) =>
  node.modifiers?.some((modifier) => modifier.kind === kind) ?? false;

const statementsOf = (node: Node): readonly Statement[] =>
  isBlock(node) ||
  isSourceFile(node) ||
  isModuleBlock(node) ||
  isCaseClause(node) ||
  isDefaultClause(node)
    ? node.statements
    : [];

const isNameOf = (node: Node) =>
  "name" in node.parent && node.parent.name === node;

const isPropertyNameOf = (node: Node) =>
  "propertyName" in node.parent && node.parent.propertyName === node;

const isObjectMember = (node: Node) =>
  isPropertyAssignment(node) ||
  isShorthandPropertyAssignment(node) ||
  isMethodDeclaration(node) ||
  isAccessorDeclaration(node);

const isValueHolder = (node: Node) =>
  isVariableDeclaration(node) ||
  isPropertyDeclaration(node) ||
  isPropertyAssignment(node);

type Annotated =
  | FunctionLikeDeclaration
  | ClassLikeDeclaration
  | VariableDeclaration
  | PropertyDeclaration
  | PropertyAssignment;

const writtenName = (member: ObjectLiteralElementLike) => {
  if (isSpreadAssignment(member)) {
    return undefined;
  }
  const { name } = member;
  if (isComputedPropertyName(name)) {
    return isNumericOrStringLikeLiteral(name.expression)
      ? name.expression.text
      : undefined;
  }
  return name.text;
};

const constituentsOf = async (type: Type) =>
  type.isUnionType() ||
  type.isIntersectionType() ||
  type.isTemplateLiteralType()
    ? ((await type.getTypes()) ?? [])
    : [];

const literals = new Set([
  SyntaxKind.ObjectLiteralExpression,
  SyntaxKind.ArrayLiteralExpression,
  SyntaxKind.ArrowFunction,
  SyntaxKind.FunctionExpression,
  SyntaxKind.StringLiteral,
  SyntaxKind.NumericLiteral,
  SyntaxKind.NoSubstitutionTemplateLiteral,
  SyntaxKind.TemplateExpression,
  SyntaxKind.TrueKeyword,
  SyntaxKind.FalseKeyword,
  SyntaxKind.NullKeyword,
  SyntaxKind.SpreadElement,
]);

const inert = new Set([
  SyntaxKind.ImportDeclaration,
  SyntaxKind.ExportDeclaration,
  SyntaxKind.InterfaceDeclaration,
  SyntaxKind.TypeAliasDeclaration,
  SyntaxKind.JsxClosingElement,
]);

function sourceFilesOf(root: string, metafiles: readonly Metafile[]) {
  const files = new Set<string>();
  for (const metafile of metafiles) {
    for (const input of Object.keys(metafile.inputs)) {
      const file = path.resolve(input);
      if (
        !/^[a-z][\w-]+:/.test(input) &&
        /\.[cm]?[jt]sx?$/.test(file) &&
        !path.relative(root, file).startsWith("..") &&
        !file.split(path.sep).includes("node_modules")
      ) {
        files.add(fs.realpathSync(file));
      }
    }
  }
  return [...files];
}

const configOf = (root: string, files: readonly string[], os: OS) => {
  const base = path.join(root, "tsconfig.json");
  const inherited = fs.existsSync(base);
  return {
    ...(inherited ? { extends: base } : {}),
    compilerOptions: {
      ...(inherited
        ? {}
        : {
            allowJs: true,
            jsx: "react-jsx",
            module: "esnext",
            moduleResolution: "bundler",
            target: "esnext",
            skipLibCheck: true,
          }),
      moduleSuffixes: [`.${os}`, ".native", ""],
    },
    files,
    include: [],
  };
};

export class AvailabilityChecker {
  #api: API | undefined;
  #open: string[] = [];

  async check(project: Project, builds: readonly Build[]) {
    const targets = builds.map((build) => ({
      build,
      files: sourceFilesOf(project.root, build.metafiles),
      config: path.join(
        project.root,
        "dist",
        `tsconfig.${build.platform.os}.json`,
      ),
    }));
    const files = [...new Set(targets.flatMap((target) => target.files))];
    this.#api ??= new API({ cwd: project.root });
    if (this.#open.length > 0) {
      await this.#api.updateSnapshot({ closeProjects: this.#open });
    }
    this.#open = [];
    if (files.length === 0) {
      return;
    }
    fs.mkdirSync(path.join(project.root, "dist"), { recursive: true });
    for (const { build, files: included, config } of targets) {
      fs.writeFileSync(
        config,
        `${JSON.stringify(configOf(project.root, included, build.platform.os), null, 2)}\n`,
      );
    }
    this.#open = targets.map((target) => target.config);
    const snapshot = await this.#api.updateSnapshot({
      openProjects: this.#open,
      fileChanges: { invalidateAll: true },
    });
    const problems = new Set<string>();
    for (const { build, files: included, config } of targets) {
      const typescript = snapshot.getProject(config);
      if (typescript === undefined) {
        throw new Error(`TypeScript opened no project for ${config}`);
      }
      await new Checker(typescript, project, build, files, problems).check(
        included,
      );
    }
    if (problems.size > 0) {
      throw new Error([...problems].join("\n"));
    }
  }

  async close() {
    await this.#api?.close();
  }
}

class Checker {
  #project: TypeScriptProject;
  #checker: TypeScriptChecker;
  #root: string;
  #apiDirectory: string;
  #files: Set<string>;
  #problems: Set<string>;
  #minimum: ClauseSet;
  #platform: OS;
  #entries: Set<string>;
  #available: number | undefined;
  #symbols = new Map<Node, TypeScriptSymbol | undefined>();
  #imports = new Set<Node>();
  #requirements = new Map<number, ClauseSet>();
  #overloads = new Map<number, readonly Node[]>();
  #annotations = new Map<Node, ClauseSet>();
  #facts: [Map<Node, ClauseSet>, Map<Node, ClauseSet>] = [new Map(), new Map()];
  #types = new Map<Node, Type | undefined>();
  #annotated = new Map<number, TypeScriptSymbol[]>();

  constructor(
    typescript: TypeScriptProject,
    project: Project,
    build: Build,
    files: readonly string[],
    problems: Set<string>,
  ) {
    this.#project = typescript;
    this.#checker = typescript.checker;
    this.#root = project.root;
    this.#apiDirectory = project.apiDirectory;
    this.#files = new Set(files);
    this.#problems = problems;
    this.#minimum = clausesOfPlatform(project.minimumAPILevel, build.platform);
    this.#platform = build.platform.os;
    this.#entries = new Set(
      build.entries.map((entry) => fs.realpathSync(entry)),
    );
  }

  async check(files: readonly string[]) {
    this.#available = await this.#availableSymbol(this.#apiDirectory);
    for (const file of files) {
      const source = await this.#project.program.getSourceFile(file);
      if (source === undefined) {
        throw new Error(`the TypeScript program has no ${file}`);
      }
      const { identifiers, properties, values } = this.#collect(source);
      const symbols = await this.#checker.getSymbolAtLocation(identifiers);
      for (const [index, node] of identifiers.entries()) {
        await this.#use(
          node,
          isShorthandPropertyAssignment(node.parent)
            ? await this.#checker.getShorthandAssignmentValueSymbol(node.parent)
            : symbols[index],
          node.text,
        );
      }
      for (const node of properties) {
        await this.#use(node, await this.#propertySymbol(node), node.text);
      }
      for (const node of values) {
        await this.#useValue(node);
      }
      for (const statement of source.statements) {
        if (!isExportDeclaration(statement) || statement.isTypeOnly) {
          continue;
        }
        const { exportClause } = statement;
        const elements =
          exportClause !== undefined && isNamedExports(exportClause)
            ? exportClause.elements
            : undefined;
        const exported = (elements ?? []).filter(
          (specifier) => !specifier.isTypeOnly,
        );
        if (statement.moduleSpecifier === undefined) {
          for (const specifier of exported) {
            const local =
              await this.#checker.getExportSpecifierLocalTargetSymbol(
                specifier,
              );
            if (local !== undefined) {
              await this.#useImport(local);
            }
          }
        } else if (exported.length > 0 || elements === undefined) {
          await this.#importModule(statement);
        }
      }
      if (this.#entries.has(file)) {
        for (const statement of source.statements) {
          if (
            (isFunctionDeclaration(statement) ||
              isClassDeclaration(statement) ||
              isInterfaceDeclaration(statement)) &&
            statement.name !== undefined &&
            hasModifier(statement, SyntaxKind.DefaultKeyword)
          ) {
            await this.#useEntry(statement.name);
          }
        }
      }
    }
  }

  #collect(source: SourceFile) {
    const identifiers: (Identifier | StringLiteralLikeNode)[] = [];
    const properties: (Identifier | StringLiteralLikeNode)[] = [];
    const values: Expression[] = [];
    const visit = (node: Node, checked: boolean) => {
      for (const tag of annotationTags(node)) {
        this.#parse(tagText(tag), tag);
      }
      const extended =
        isExpressionWithTypeArguments(node) &&
        isHeritageClause(node.parent) &&
        node.parent.token === SyntaxKind.ExtendsKeyword &&
        isClassLikeDeclaration(node.parent.parent);
      if (inert.has(node.kind) || (isTypeNode(node) && !extended)) {
        checked = false;
      }
      if (checked) {
        if (isCallOrNewExpression(node)) {
          values.push(
            ...(node.arguments ?? []).filter(
              (argument) => !literals.has(argument.kind),
            ),
          );
        } else if (isSpreadAssignment(node) || isJsxSpreadAttribute(node)) {
          values.push(node.expression);
        }
      }
      if (checked && isIdentifier(node)) {
        const { parent } = node;
        const property =
          isJsxAttribute(parent) ||
          (isObjectMember(parent) &&
            isObjectLiteralExpression(parent.parent) &&
            parent.name === node) ||
          (isBindingElement(parent) &&
            isObjectBindingPattern(parent.parent) &&
            (parent.propertyName ?? parent.name) === node);
        if (property) {
          properties.push(node);
        }
        if (
          isShorthandPropertyAssignment(parent) ||
          (!property &&
            !isPropertyNameOf(node) &&
            (!isNameOf(node) || isPropertyAccessExpression(parent)))
        ) {
          identifiers.push(node);
        }
      }
      if (checked && isStringLiteralLikeNode(node)) {
        const { parent } = node;
        const member = isComputedPropertyName(parent) ? parent.parent : parent;
        if (
          (isObjectMember(member) &&
            isObjectLiteralExpression(member.parent) &&
            (member.name === node || member.name === parent)) ||
          (isBindingElement(member) &&
            isObjectBindingPattern(member.parent) &&
            (member.propertyName === node || member.propertyName === parent))
        ) {
          properties.push(node);
        } else if (
          isElementAccessExpression(parent) &&
          parent.argumentExpression === node
        ) {
          identifiers.push(node);
        }
      }
      if (
        checked &&
        isObjectLiteralExpression(node) &&
        node.properties.some(
          (member) =>
            !isSpreadAssignment(member) &&
            isComputedPropertyName(member.name) &&
            !isStringLiteralLikeNode(member.name.expression),
        )
      ) {
        values.push(node);
      }
      node.forEachChild((child) => visit(child, checked));
    };
    source.forEachChild((child) => visit(child, true));
    return { identifiers, properties, values };
  }

  async #useValue(node: Expression) {
    const expected = await this.#checker.getContextualType(node);
    if (expected === undefined) {
      return;
    }
    let annotated = this.#annotated.get(expected.id);
    if (annotated === undefined) {
      const found = new Map<string, TypeScriptSymbol>();
      for (const candidate of [expected, ...(await constituentsOf(expected))]) {
        for (const property of await this.#checker.getPropertiesOfType(
          candidate,
        )) {
          if (!isUniverse(await this.#requirementOf(property))) {
            found.set(property.name, property);
          }
        }
      }
      annotated = [...found.values()];
      this.#annotated.set(expected.id, annotated);
    }
    const type =
      annotated.length > 0
        ? await this.#checker.getTypeAtLocation(node)
        : undefined;
    if (type === undefined) {
      return;
    }
    const named = new Set(
      (isObjectLiteralExpression(node) ? node.properties : []).map(writtenName),
    );
    for (const property of annotated) {
      const own = await this.#checker.getPropertyOfType(type, property.name);
      if (
        !named.has(property.name) &&
        own !== undefined &&
        (await this.#target(own)).id !== (await this.#target(property)).id
      ) {
        await this.#use(node, property, property.name);
      }
    }
  }

  async #use(node: Node, symbol: TypeScriptSymbol | undefined, name: string) {
    if (symbol === undefined) {
      return;
    }
    await this.#useImport(symbol);
    const needed =
      (await this.#callRequirement(node, symbol)) ??
      (await this.#requirementOf(symbol));
    if (isUniverse(needed)) {
      return;
    }
    const proven = await this.#factsAt(node);
    if (proven.length === 0 || subtract(proven, needed).length === 0) {
      return;
    }
    if (this.#isForeign(needed)) {
      this.#problems.add(
        t("availability.foreignUse", this.#foreign(needed, node, name)),
      );
      return;
    }
    this.#problems.add(
      t("availability.needs", this.#shortfall(proven, needed, node, name)),
    );
  }

  async #useImport(symbol: TypeScriptSymbol) {
    let declaration =
      symbol.flags & SymbolFlags.Alias
        ? await symbol.declarations.at(0)?.resolve(this.#project)
        : undefined;
    while (declaration !== undefined && !isImportDeclaration(declaration)) {
      declaration = isSourceFile(declaration) ? undefined : declaration.parent;
    }
    if (declaration !== undefined) {
      await this.#importModule(declaration);
    }
  }

  async #importModule(declaration: ImportDeclaration | ExportDeclaration) {
    const name = declaration.moduleSpecifier;
    if (
      this.#imports.has(declaration) ||
      name === undefined ||
      !isStringLiteralLikeNode(name)
    ) {
      return;
    }
    this.#imports.add(declaration);
    const symbol = await this.#checker.getSymbolAtLocation(name);
    const module = await symbol?.declarations.at(0)?.resolve(this.#project);
    if (
      module === undefined ||
      !isSourceFile(module) ||
      this.#files.has(module.fileName)
    ) {
      return;
    }
    this.#requireMinimum(
      this.#moduleRequirement(module),
      name,
      name.text,
      (options) => t("availability.importNeeds", options),
    );
  }

  #moduleRequirement(source: SourceFile) {
    const first = source.statements.at(0);
    if (first === undefined || !isImportDeclaration(first)) {
      return universe;
    }
    return this.#parseTags(
      annotationTags(first).map((tag) => ({ text: tagText(tag), node: tag })),
      true,
    );
  }

  async #useEntry(name: Identifier) {
    const symbol = await this.#checker.getSymbolAtLocation(name);
    this.#requireMinimum(
      symbol === undefined ? universe : await this.#requirementOf(symbol),
      name,
      name.text,
      (options) => t("availability.entryNeeds", options),
    );
  }

  #requireMinimum(
    needed: ClauseSet,
    node: Node,
    name: string,
    message: (options: Shortfall) => string,
  ) {
    if (isUniverse(needed)) {
      return;
    }
    if (this.#isForeign(needed)) {
      this.#problems.add(
        t("availability.foreign", this.#foreign(needed, node, name)),
      );
      return;
    }
    if (subtract(this.#minimum, needed).length > 0) {
      this.#problems.add(
        message(this.#shortfall(this.#minimum, needed, node, name)),
      );
    }
  }

  #shortfall(
    proven: ClauseSet,
    needed: ClauseSet,
    node: Node,
    name: string,
  ): Shortfall {
    const relevant = needed.filter(
      (clause) => clause.os === undefined || clause.os === this.#platform,
    );
    const { requirement, fields } = describeNeeded(proven, relevant);
    return {
      location: this.#location(node),
      name,
      requirement,
      fields,
    };
  }

  #isForeign(needed: ClauseSet) {
    return (
      needed.length > 0 &&
      needed.every(
        (clause) => clause.os !== undefined && clause.os !== this.#platform,
      )
    );
  }

  #foreign(needed: ClauseSet, node: Node, name: string) {
    const platforms = [
      ...new Set(
        needed
          .map((clause) => clause.os)
          .filter((os): os is OS => os !== undefined),
      ),
    ];
    return {
      location: this.#location(node),
      name,
      systems: conjunctions.format(platforms.map((os) => systems[os])),
      build: systems[this.#platform],
      os: platforms[0],
    };
  }

  #location(node: Node) {
    const source = sourceFileOf(node);
    const { line, character } = source.getLineAndCharacterOfPosition(
      node.getStart(source),
    );
    return `${path.relative(this.#root, source.fileName)}:${line + 1}:${character + 1}`;
  }

  #parse(text: string, node: Node): Clause | undefined {
    const { clause, invalid, repeated } = parseAnnotation(text);
    if (invalid !== undefined) {
      this.#problems.add(
        t("availability.invalidEntry", {
          location: this.#location(node),
          entry: invalid,
        }),
      );
    } else if (repeated !== undefined) {
      this.#problems.add(
        t("availability.repeatedEntry", {
          location: this.#location(node),
          kind: repeated,
        }),
      );
    }
    return clause;
  }

  #parseTags(
    tags: readonly { text: string; node?: Node }[],
    external: boolean,
  ): ClauseSet {
    if (tags.length === 0) {
      return universe;
    }
    const clauses: Clause[] = [];
    for (const { text, node } of tags) {
      const clause =
        external && node !== undefined
          ? this.#parse(text, node)
          : parseAnnotation(text).clause;
      if (clause !== undefined) {
        clauses.push(clause);
      }
    }
    return clauses.length === 0 ? universe : normalizeSet(clauses);
  }

  async #target(symbol: TypeScriptSymbol) {
    return symbol.flags & SymbolFlags.Alias
      ? await this.#checker.getAliasedSymbol(symbol)
      : symbol;
  }

  async #symbolOf(node: Node) {
    if (!this.#symbols.has(node)) {
      const symbol = await this.#checker.getSymbolAtLocation(node);
      this.#symbols.set(
        node,
        symbol === undefined ? undefined : await this.#target(symbol),
      );
    }
    return this.#symbols.get(node);
  }

  async #requirementOf(symbol: TypeScriptSymbol) {
    const target = await this.#target(symbol);
    let requirement = this.#requirements.get(target.id);
    if (requirement === undefined) {
      const declaration = await (
        target.valueDeclaration ?? target.declarations.at(0)
      )?.resolve(this.#project);
      const external =
        declaration !== undefined &&
        !this.#files.has(sourceFileOf(declaration).fileName);
      const overloads = await this.#overloadsOf(target);
      if (overloads.length > 1) {
        requirement = emptySet;
        for (const overload of overloads) {
          requirement = either(requirement, this.#declared(overload));
        }
      } else {
        const tags = (await this.#checker.getJsDocTagsOfSymbol(target))
          .filter((tag) => tag.name === "available")
          .map((tag) => ({ text: tag.text ?? "", node: declaration }));
        requirement = this.#parseTags(tags, external);
      }
      if (external) {
        requirement = both(
          requirement,
          this.#moduleRequirement(sourceFileOf(declaration)),
        );
      }
      this.#requirements.set(target.id, requirement);
    }
    return requirement;
  }

  async #overloadsOf(symbol: TypeScriptSymbol) {
    let overloads = this.#overloads.get(symbol.id);
    if (overloads === undefined) {
      overloads =
        symbol.declarations.length < 2
          ? []
          : (
              await Promise.all(
                symbol.declarations.map((declaration) =>
                  declaration.resolve(this.#project),
                ),
              )
            )
              .filter((declaration) => declaration !== undefined)
              .filter(
                (declaration) =>
                  isFunctionDeclaration(declaration) ||
                  isMethodSignatureDeclaration(declaration) ||
                  isMethodDeclaration(declaration),
              );
      this.#overloads.set(symbol.id, overloads);
    }
    return overloads;
  }

  #declared(declaration: Node) {
    const external = !this.#files.has(sourceFileOf(declaration).fileName);
    return this.#parseTags(
      annotationTags(declaration).map((tag) => ({
        text: tagText(tag),
        node: tag,
      })),
      external,
    );
  }

  async #callRequirement(node: Node, symbol: TypeScriptSymbol) {
    const callee =
      isPropertyAccessExpression(node.parent) && node.parent.name === node
        ? node.parent
        : node;
    const call = callee.parent;
    if (
      !isCallOrNewExpression(call) ||
      call.expression !== callee ||
      (await this.#overloadsOf(await this.#target(symbol))).length < 2
    ) {
      return undefined;
    }
    const signature = await this.#checker.getResolvedSignature(call);
    const declaration = await signature?.declaration?.resolve(this.#project);
    return declaration === undefined
      ? undefined
      : both(await this.#requirementOf(symbol), this.#declared(declaration));
  }

  async #annotationOf(node: Annotated) {
    let requirement = this.#annotations.get(node);
    if (requirement === undefined) {
      requirement = universe;
      const name =
        isArrowFunction(node) || isConstructorDeclaration(node)
          ? undefined
          : node.name;
      const symbol =
        name !== undefined && isIdentifier(name)
          ? await this.#checker.getSymbolAtLocation(name)
          : undefined;
      if (symbol !== undefined) {
        requirement = both(requirement, await this.#requirementOf(symbol));
      }
      requirement = both(
        requirement,
        this.#parseTags(
          annotationTags(node).map((tag) => ({
            text: tagText(tag),
            node: tag,
          })),
          false,
        ),
      );
      this.#annotations.set(node, requirement);
    }
    return requirement;
  }

  async #propertySymbol(name: Identifier | StringLiteralLikeNode) {
    const member = isComputedPropertyName(name.parent)
      ? name.parent.parent
      : name.parent;
    const container = member.parent;
    if (!this.#types.has(container)) {
      this.#types.set(
        container,
        isObjectBindingPattern(container)
          ? await this.#checker.getTypeAtLocation(container)
          : isObjectLiteralExpression(container) || isJsxAttributes(container)
            ? await this.#checker.getContextualType(container)
            : undefined,
      );
    }
    const type = this.#types.get(container);
    if (type === undefined) {
      return undefined;
    }
    for (const candidate of [type, ...(await constituentsOf(type))]) {
      const property = await this.#checker.getPropertyOfType(
        candidate,
        name.text,
      );
      if (property !== undefined) {
        return property;
      }
    }
    return undefined;
  }

  async #factsAt(reference: Node): Promise<ClauseSet> {
    let facts = this.#minimum;
    let crossed = false;
    for (let child = reference; !isSourceFile(child); child = child.parent) {
      const { parent } = child;
      facts = both(facts, await this.#provenBy(parent, child, crossed));
      if (facts.length === 0) {
        return emptySet;
      }
      crossed ||= isFunctionLikeDeclaration(parent);
    }
    return facts;
  }

  async #provenBy(
    parent: Node,
    child: Node,
    crossed: boolean,
  ): Promise<ClauseSet> {
    let proven = universe;
    if (isIfStatement(parent)) {
      if (child === parent.thenStatement) {
        proven = await this.#factsOf(parent.expression, true);
      } else if (child === parent.elseStatement) {
        proven = await this.#factsOf(parent.expression, false);
      }
    } else if (isConditionalExpression(parent)) {
      if (child === parent.whenTrue) {
        proven = await this.#factsOf(parent.condition, true);
      } else if (child === parent.whenFalse) {
        proven = await this.#factsOf(parent.condition, false);
      }
    } else if (isBinaryExpression(parent) && child === parent.right) {
      const operator = parent.operatorToken.kind;
      if (operator === SyntaxKind.AmpersandAmpersandToken) {
        proven = await this.#factsOf(parent.left, true);
      } else if (operator === SyntaxKind.BarBarToken) {
        proven = await this.#factsOf(parent.left, false);
      }
    }
    for (const statement of statementsOf(parent)) {
      if (statement === child) {
        break;
      }
      if (
        isIfStatement(statement) &&
        statement.elseStatement === undefined &&
        exits(statement.thenStatement)
      ) {
        proven = both(proven, await this.#factsOf(statement.expression, false));
      }
    }
    if (
      isFunctionLikeDeclaration(parent) ||
      (isClassLikeDeclaration(parent) &&
        (crossed ||
          (isPropertyDeclaration(child) &&
            !hasModifier(child, SyntaxKind.StaticKeyword)))) ||
      (isValueHolder(parent) && crossed && child === parent.initializer)
    ) {
      proven = both(proven, await this.#annotationOf(parent));
    }
    return proven;
  }

  async #factsOf(node: Expression, outcome: boolean): Promise<ClauseSet> {
    const cache = this.#facts[Number(outcome)];
    let facts = cache.get(node);
    if (facts === undefined) {
      cache.set(node, universe);
      facts = await this.#computeFacts(node, outcome);
      cache.set(node, facts);
    }
    return facts;
  }

  async #computeFacts(node: Expression, outcome: boolean): Promise<ClauseSet> {
    if (isIdentifier(node)) {
      const value = await this.#constant(node);
      return value === node ? universe : await this.#factsOf(value, outcome);
    }
    if (isParenthesizedExpression(node)) {
      return this.#factsOf(node.expression, outcome);
    }
    if (isPrefixUnaryExpression(node)) {
      return node.operator === SyntaxKind.ExclamationToken
        ? this.#factsOf(node.operand, !outcome)
        : universe;
    }
    if (isCallExpression(node)) {
      if (!(await this.#isAvailable(node.expression))) {
        return universe;
      }
      const { clauses, certain } = await this.#guardOf(node.arguments ?? []);
      if (outcome) {
        return clauses;
      }
      return certain ? negate(clauses) : universe;
    }
    if (isBinaryExpression(node)) {
      const operator = node.operatorToken.kind;
      if (operator === SyntaxKind.AmpersandAmpersandToken) {
        return outcome
          ? both(
              await this.#factsOf(node.left, true),
              await this.#factsOf(node.right, true),
            )
          : either(
              await this.#factsOf(node.left, false),
              both(
                await this.#factsOf(node.left, true),
                await this.#factsOf(node.right, false),
              ),
            );
      }
      if (operator === SyntaxKind.BarBarToken) {
        return outcome
          ? either(
              await this.#factsOf(node.left, true),
              both(
                await this.#factsOf(node.left, false),
                await this.#factsOf(node.right, true),
              ),
            )
          : both(
              await this.#factsOf(node.left, false),
              await this.#factsOf(node.right, false),
            );
      }
      const negated =
        operator === SyntaxKind.ExclamationEqualsEqualsToken ||
        operator === SyntaxKind.ExclamationEqualsToken;
      if (
        negated ||
        operator === SyntaxKind.EqualsEqualsEqualsToken ||
        operator === SyntaxKind.EqualsEqualsToken
      ) {
        const left = await this.#constant(node.left);
        const right = await this.#constant(node.right);
        const [system, literal] = isSystemReference(left)
          ? [left, right]
          : [right, left];
        if (isSystemReference(system) && isStringLiteralLikeNode(literal)) {
          const actual = (literal.text === this.#platform) !== negated;
          return actual === outcome ? universe : emptySet;
        }
      }
    }
    return universe;
  }

  async #constant(node: Expression) {
    for (const seen = new Set<Node>(); isIdentifier(node);) {
      const symbol = await this.#symbolOf(node);
      const declaration = await symbol?.valueDeclaration?.resolve(
        this.#project,
      );
      if (
        declaration === undefined ||
        !isVariableDeclaration(declaration) ||
        declaration.initializer === undefined ||
        !(declaration.parent.flags & NodeFlags.Const) ||
        seen.has(declaration)
      ) {
        break;
      }
      seen.add(declaration);
      node = declaration.initializer;
    }
    return node;
  }

  async #isAvailable(node: Expression) {
    const name = isPropertyAccessExpression(node) ? node.name : node;
    return (
      this.#available !== undefined &&
      isIdentifier(name) &&
      (await this.#symbolOf(name))?.id === this.#available
    );
  }

  async #parseLiteralBound(
    node: Expression,
    parseBound: (text: string) => number[] | undefined,
  ): Promise<number[] | undefined> {
    const value = await this.#constant(node);
    if (isNumericLiteral(value)) {
      return parseBound(String(Number(value.text)));
    }
    if (isStringLiteralLikeNode(value)) {
      return parseBound(value.text);
    }
    return undefined;
  }

  async #parseRangeExpression(
    node: Expression,
    parseBound: (text: string) => number[] | undefined,
    allowString: boolean,
  ): Promise<{ range?: Range; certain: boolean }> {
    const value = await this.#constant(node);
    if (value.kind === SyntaxKind.TrueKeyword) {
      return { range: { min: [] }, certain: true };
    }
    if (
      isNumericLiteral(value) ||
      (allowString && isStringLiteralLikeNode(value))
    ) {
      const min = await this.#parseLiteralBound(value, parseBound);
      return min === undefined
        ? { certain: false }
        : { range: { min }, certain: true };
    }
    if (!isObjectLiteralExpression(value)) {
      return { certain: false };
    }
    let min: number[] | undefined;
    let below: number[] | undefined;
    let certain = true;
    for (const property of value.properties) {
      if (
        !isPropertyAssignment(property) ||
        isComputedPropertyName(property.name)
      ) {
        certain = false;
        continue;
      }
      const key = property.name.text;
      if (key !== "minimum" && key !== "below") {
        return { certain: false };
      }
      const boundValue = await this.#constant(property.initializer);
      if (
        !isNumericLiteral(boundValue) &&
        !(allowString && isStringLiteralLikeNode(boundValue))
      ) {
        certain = false;
        continue;
      }
      const parsed = await this.#parseLiteralBound(boundValue, parseBound);
      if (parsed === undefined) {
        return { certain: false };
      }
      if (key === "minimum") {
        min = parsed;
      } else {
        below = parsed;
      }
    }
    if (min === undefined && below === undefined) {
      return { range: certain ? undefined : { min: [] }, certain: false };
    }
    if (
      (below !== undefined && compareVersion(below, []) <= 0) ||
      (min !== undefined && below !== undefined && versionAtLeast(min, below))
    ) {
      return { certain: false };
    }
    return { range: { min: min ?? [], below }, certain };
  }

  async #guardItem(argument: Expression): Promise<Guard> {
    const object = await this.#constant(argument);
    if (!isObjectLiteralExpression(object)) {
      return { clauses: universe, certain: false };
    }
    let certain = true;
    let apiLevel: Range | undefined;
    let iOSRange: Range | undefined;
    let hasIOS = false;
    let jailbroken: true | undefined;
    let androidRange: Range | undefined;
    let hasAndroid = false;
    let unknownOS = false;
    for (const property of object.properties) {
      if (
        !isPropertyAssignment(property) ||
        isComputedPropertyName(property.name)
      ) {
        certain = false;
        unknownOS = true;
        continue;
      }
      const kind = property.name.text;
      const value = await this.#constant(property.initializer);
      switch (kind) {
        case "apiLevel": {
          const level = isNumericLiteral(value)
            ? parsePositiveInteger(String(Number(value.text)))
            : undefined;
          if (level === undefined) {
            certain = false;
          } else {
            apiLevel = { min: [level] };
          }
          break;
        }
        case "jailbroken":
          if (value.kind === SyntaxKind.TrueKeyword) {
            jailbroken = true;
            hasIOS = true;
          } else {
            certain = false;
            unknownOS = true;
          }
          break;
        case "iOS": {
          const parsed = await this.#parseRangeExpression(
            value,
            parseVersion,
            true,
          );
          certain &&= parsed.certain;
          if (parsed.range !== undefined) {
            hasIOS = true;
            iOSRange =
              parsed.range.min.length === 0 && parsed.range.below === undefined
                ? undefined
                : parsed.range;
          } else {
            unknownOS = true;
          }
          break;
        }
        case "android": {
          const parsed = await this.#parseRangeExpression(
            value,
            (part) => {
              const sdk = parsePositiveInteger(part);
              return sdk === undefined ? undefined : [sdk];
            },
            false,
          );
          certain &&= parsed.certain;
          if (
            parsed.range !== undefined &&
            (parsed.range.below === undefined ||
              compareVersion(parsed.range.below, [2]) >= 0)
          ) {
            hasAndroid = true;
            androidRange =
              parsed.range.min.length === 0 && parsed.range.below === undefined
                ? undefined
                : parsed.range;
          } else {
            unknownOS = true;
          }
          break;
        }
        default:
          certain = false;
          unknownOS = true;
          break;
      }
    }
    if (unknownOS || (!hasIOS && !hasAndroid)) {
      return { clauses: [{ apiLevel }], certain: certain && !unknownOS };
    }
    const clauses: Clause[] = [];
    if (hasIOS) {
      clauses.push({
        apiLevel,
        os: "ios",
        version: iOSRange,
        jailbroken,
      });
    }
    if (hasAndroid) {
      clauses.push({
        apiLevel,
        os: "android",
        version: androidRange,
      });
    }
    return { clauses: normalizeSet(clauses), certain };
  }

  async #guardOf(args: readonly Expression[]): Promise<Guard> {
    if (args.length === 0) {
      return { clauses: emptySet, certain: false };
    }
    let clauses = emptySet;
    let certain = true;
    for (const argument of args) {
      const item = await this.#guardItem(argument);
      clauses = either(clauses, item.clauses);
      certain &&= item.certain;
    }
    return { clauses, certain };
  }

  async #availableSymbol(apiDirectory: string) {
    const source = await this.#project.program.getSourceFile(
      fs.realpathSync(path.join(apiDirectory, "index.d.ts")),
    );
    const name = source?.statements
      .filter(isFunctionDeclaration)
      .map((statement) => statement.name)
      .find((name) => name?.text === "available");
    return name === undefined
      ? undefined
      : (await this.#checker.getSymbolAtLocation(name))?.id;
  }
}

const isSystemReference = (node: Expression) =>
  isPropertyAccessExpression(node) &&
  isIdentifier(node.name) &&
  ((node.name.text === "EXPO_OS" &&
    isPropertyAccessExpression(node.expression) &&
    isIdentifier(node.expression.name) &&
    node.expression.name.text === "env" &&
    isIdentifier(node.expression.expression) &&
    node.expression.expression.text === "process") ||
    (node.name.text === "OS" &&
      isIdentifier(node.expression) &&
      node.expression.text === "Platform"));

function sourceFileOf(node: Node) {
  while (!isSourceFile(node)) {
    node = node.parent;
  }
  return node;
}
