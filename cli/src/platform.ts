export const systems = { ios: "iOS", android: "Android" } as const;

export type OS = keyof typeof systems;

export const isOS = (name: string): name is OS => Object.hasOwn(systems, name);

export interface IOSCondition {
  readonly minimumVersion: readonly number[];
  readonly belowVersion?: readonly number[];
  readonly jailbroken?: true;
}

export interface AndroidCondition {
  readonly minimumSDK: number;
  readonly belowSDK?: number;
}

export type Platform =
  | { readonly os: "ios"; readonly conditions: readonly IOSCondition[] }
  | {
      readonly os: "android";
      readonly conditions: readonly AndroidCondition[];
    };
