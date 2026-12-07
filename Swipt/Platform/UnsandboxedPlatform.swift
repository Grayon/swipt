import Foundation
import LibSwipt
import UIKit
import os

nonisolated enum UnsandboxedPlatform {
    private static let logger = Logger(subsystem: Bundle.main.bundleIdentifier ?? "Swipt", category: "platform")

    static let isActive = LibSwiptIsJailbroken()

    @MainActor
    static func start() {
        guard isActive else { return }
        removeMemoryLimit()
        allowNetworkAccess()
        for name in [UIApplication.didEnterBackgroundNotification, UIApplication.willEnterForegroundNotification] {
            NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { _ in
                removeMemoryLimit()
            }
        }
    }

    private static let settleQueue = DispatchQueue(label: "io.nekohasekai.swipt.memorystatus", qos: .utility)

    // XNU treats memlimit <= 0 as a reset to the default task limit, and MEMORYSTATUS_CMD_SET_JETSAM_HIGH_WATER_MARK (5)
    // sets both active and inactive limits without MEMORYSTATUS_MEMLIMIT_ATTR_FATAL (xnu-12377.1.9,
    // memstat_set_memlimits_locked, memorystatus_cmd_set_jetsam_memory_limit). RunningBoard rewrites both limits with
    // MEMORYSTATUS_CMD_SET_MEMLIMIT_PROPERTIES (7) on launch and scene state changes, dispatched asynchronously
    // (RunningBoard 24C5037i, -[RBProcess _applyState:] 0x2470d02cc, -[RBProcess _lock_applyMemoryLimits] 0x2470c0cac).
    static func removeMemoryLimit() {
        guard isActive else { return }
        applyUnlimitedHighWaterMark()
        settleQueue.asyncAfter(deadline: .now() + 1) {
            applyUnlimitedHighWaterMark()
        }
    }

    private static func applyUnlimitedHighWaterMark() {
        let rtldDefault = UnsafeMutableRawPointer(bitPattern: -2)
        guard let symbol = dlsym(rtldDefault, "memorystatus_control") else { return }
        typealias MemoryStatusControl = @convention(c) (UInt32, Int32, UInt32, UnsafeMutableRawPointer?, Int) -> Int32
        let status = unsafeBitCast(symbol, to: MemoryStatusControl.self)(5, getpid(), UInt32(Int32.max), nil, 0)
        if status != 0 {
            logger.error("memorystatus_control failed: \(status)")
        }
    }

    // On China-region (GreenTea) devices CommCenter defaults both cellular and Wi-Fi data policies to kDeny before any
    // prompt, and kCUPolicyGet/kCUPolicySet require com.apple.CommCenter.fine-grained data-allowed-write
    // (CommCenter 24C5037i, default rules 0x10002220c/0x1000221ec, request entitlement check 0x100011920).
    private static func allowNetworkAccess() {
        guard let bundleID = Bundle.main.bundleIdentifier else { return }
        DispatchQueue.global(qos: .utility).async {
            guard let handle = dlopen("/System/Library/Frameworks/CoreTelephony.framework/CoreTelephony", RTLD_NOW),
                let createSymbol = dlsym(handle, "_CTServerConnectionCreate"),
                let copySymbol = dlsym(handle, "_CTServerConnectionCopyCellularUsagePolicy"),
                let setSymbol = dlsym(handle, "_CTServerConnectionSetCellularUsagePolicy")
            else { return }

            typealias Create = @convention(c) (CFAllocator?, UnsafeRawPointer?, UnsafeRawPointer?) -> Unmanaged<AnyObject>?
            typealias CopyPolicy =
                @convention(c) (AnyObject, CFString, UnsafeMutablePointer<Unmanaged<CFDictionary>?>) -> Int64
            typealias SetPolicy = @convention(c) (AnyObject, CFString, CFDictionary) -> Int64

            guard
                let connection = unsafeBitCast(createSymbol, to: Create.self)(kCFAllocatorDefault, nil, nil)?
                    .takeRetainedValue()
            else { return }
            let cellularKey = "kCTCellularDataUsagePolicy"
            let wifiKey = "kCTWiFiDataUsagePolicy"
            let alwaysAllow = "kCTCellularDataUsagePolicyAlwaysAllow"

            var copied: Unmanaged<CFDictionary>?
            if unsafeBitCast(copySymbol, to: CopyPolicy.self)(connection, bundleID as CFString, &copied) == 0,
                let policy = copied?.takeRetainedValue() as? [String: Any],
                policy[cellularKey] as? String == alwaysAllow,
                policy[wifiKey] as? String == alwaysAllow
            {
                return
            }
            let wanted = [cellularKey: alwaysAllow, wifiKey: alwaysAllow] as CFDictionary
            let status = unsafeBitCast(setSymbol, to: SetPolicy.self)(connection, bundleID as CFString, wanted)
            if status != 0 {
                logger.error("CoreTelephony data policy update failed: \(status)")
            }
        }
    }
}
