import Foundation
import notify

nonisolated enum LocalBacklight {
    private static let displayStatusKey = "com.apple.iokit.hid.displayStatus"
    private static let blankedScreenKey = "com.apple.springboard.hasBlankedScreen"
    private static let backlight = Backlight()

    // BLSBacklightState values 0 Off, 1 InactiveOn, 2 ActiveOn, 3 Dimmed; BLSBacklightStateIsActive is true for
    // ActiveOn and Dimmed (BacklightServices 24A446, NSStringFromBLSBacklightState 0x22582161c,
    // BLSBacklightStateIsActive 0x2258259c4).
    static var state: Int32 {
        let state = Int32(backlight.state)
        guard state & ~1 == 2 else { return state }
        // backboardd posts com.apple.springboard.hasBlankedScreen when the state of the display itself has changed
        // (BacklightServicesHost 24A446, -[BLSHOSDisplayInterface notifyDisplayBlankedIfChangedForCADisplayState:]
        // 0x22575d748; backboardd 24B5110a, 0x10000e73c). When Home woke a display that had just locked, that came
        // after the backlight became activeOn, and SpringBoard took the keys pressed before it as requests to wake
        // (iOS 27.3 24C5037i).
        return notifyState(of: displayStatusKey) == 0 || notifyState(of: blankedScreenKey) != 0 ? 0 : state
    }

    private static func notifyState(of name: String) -> UInt64 {
        var token: Int32 = 0
        notify_register_check(name, &token)
        defer { notify_cancel(token) }
        var state: UInt64 = 0
        notify_get_state(token, &state)
        return state
    }

    private final class Backlight: @unchecked Sendable {
        private typealias GetState = @convention(c) (AnyObject, Selector) -> Int
        private let controller: AnyObject
        private let getState: GetState
        private let selector = NSSelectorFromString("backlightState")

        init() {
            _ = dlopen("/System/Library/PrivateFrameworks/BacklightServices.framework/BacklightServices", RTLD_NOW)
            let type: AnyClass = NSClassFromString("BLSBacklight")!
            let sharedSelector = NSSelectorFromString("sharedBacklight")
            typealias SharedBacklight = @convention(c) (AnyClass, Selector) -> Unmanaged<AnyObject>
            let shared = unsafeBitCast(method_getImplementation(class_getClassMethod(type, sharedSelector)!), to: SharedBacklight.self)
            controller = shared(type, sharedSelector).takeUnretainedValue()
            getState = unsafeBitCast(method_getImplementation(class_getInstanceMethod(type, selector)!), to: GetState.self)
        }

        var state: Int { getState(controller, selector) }
    }
}
