/** @available apiLevel 4, iOS */
import type { CallOptions, ObservableState } from "../index";
import type { FileHandle } from "../file-system";
import type { RasterImage } from "../image";

export type DisplayState = "off" | "dimmed" | "inactiveOn" | "activeOn";

export interface DeviceInfo {
  readonly name: string;
  readonly model: string;
  readonly os: string;
  readonly build: string;
  readonly language: string;
  readonly screen: {
    readonly width: number;
    readonly height: number;
    readonly scale: number;
    readonly orientation: "portrait" | "portraitUpsideDown" | "landscape";
  };
}

export interface InstalledApplication {
  readonly bundleId: string;
  readonly name: string;
  readonly version?: string;
  readonly build?: string;
}

export interface ApplicationStateEvent {
  readonly type: "launch" | "foreground" | "background";
  readonly bundleId: string;
  readonly pid: number;
  readonly time: number;
}

export interface SimulatedLocation {
  readonly latitude: number;
  readonly longitude: number;
}

export interface UsbPowerProfile {
  readonly index: number;
  readonly maxVoltageMv: number;
  readonly maxCurrentMa: number;
  readonly maxWatts: number;
}

export interface PowerAdapterInfo {
  readonly connected: boolean;
  readonly wireless: boolean;
  readonly description?: string;
  readonly name?: string;
  readonly manufacturer?: string;
  readonly watts?: number;
  readonly voltageMv?: number;
  readonly currentMa?: number;
  readonly powerTier?: number;
  readonly familyCode?: number;
  readonly activeProfileIndex?: number;
  readonly profiles?: readonly UsbPowerProfile[];
}

export interface PowerTelemetry {
  readonly systemPowerInMw?: number;
  readonly systemVoltageInMv?: number;
  readonly systemCurrentInMa?: number;
  readonly batteryPowerMw?: number;
  readonly systemLoadMw?: number;
  readonly adapterEfficiencyLossMw?: number;
  readonly wallEnergyEstimateMw?: number;
}

export interface BatteryInfo {
  readonly level: number;
  readonly charging: boolean;
  readonly externalConnected: boolean;
  readonly fullyCharged: boolean;
  readonly voltageMv: number;
  readonly amperageMa: number;
  readonly instantAmperageMa: number;
  readonly instantBatteryPowerMw: number;
  readonly batteryDataPowerMw?: number;
  readonly cycleCount?: number;
  readonly currentCapacityMah?: number;
  readonly fullChargeCapacityMah?: number;
  readonly designCapacityMah?: number;
  readonly nominalChargeCapacityMah?: number;
  readonly healthPercent?: number;
  readonly timeRemainingMinutes?: number;
  readonly notChargingReason?: number;
  readonly slowChargingReason?: number;
  readonly thermallyLimitedSeconds?: number;
  readonly updatedAt?: number;
  readonly adapter?: PowerAdapterInfo;
  readonly telemetry?: PowerTelemetry;
}

export declare function info(options?: CallOptions): Promise<DeviceInfo>;
export declare function battery(options?: CallOptions): Promise<BatteryInfo>;
export declare function screenshot(options?: CallOptions): Promise<RasterImage>;
export declare const foregroundApplication: ObservableState<string>;
export declare const locked: ObservableState<boolean>;
export declare const displayState: ObservableState<DisplayState>;
export declare function unlock(options?: CallOptions): Promise<void>;

export declare function applicationEvents(
  options?: CallOptions,
): AsyncIterable<ApplicationStateEvent>;
export declare function installedApplications(
  options?: CallOptions,
): Promise<InstalledApplication[]>;
/** Answers a PNG file in cacheDirectory. */
export declare function applicationIcon(
  bundleId: string,
  options?: CallOptions,
): Promise<FileHandle>;
export declare function launchApplication(
  bundleId: string,
  options?: CallOptions & { url?: string; restart?: boolean },
): Promise<void>;
/**
 * Attaches a debugger to the running app, which lets it run code it writes, and
 * answers its `brk #0xf00d` requests until it asks to detach or exits. The request
 * is in x16: 1 prepares the x1 bytes at x0 for code and answers x0, or 0 when the
 * device refuses; 0 detaches. With `pid`, attaches to that process without looking
 * the app up.
 */
export declare function enableJIT(
  bundleId: string,
  options?: CallOptions & { pid?: number },
): Promise<void>;

export declare function pasteboard(
  options?: CallOptions,
): Promise<string | null>;
export declare function setPasteboard(
  text: string | null,
  options?: CallOptions,
): Promise<void>;

/**
 * The WGS-84 location Swipt simulates, kept across restarts of Swipt until it is
 * set to null or the swiplet that set it is removed. iOS reports the real location
 * while Swipt is not connected to the device, and has no call that reads the
 * simulated location back, so get answers what Swipt last set.
 */
export declare const simulatedLocation: ObservableState<SimulatedLocation | null> & {
  set(location: SimulatedLocation | null, options?: CallOptions): Promise<void>;
};
