import Foundation
import Perception

@Perceptible
final class BackgroundSettings {
    static let shared = BackgroundSettings()

    private enum Key {
        static let isEnabled = "runsInBackground"
        static let mode = "backgroundMode"
    }

    var isEnabled: Bool {
        didSet { store.set(isEnabled, for: Key.isEnabled) }
    }

    var mode: BackgroundMode {
        didSet { store.set(mode, for: Key.mode) }
    }

    private let store = PreferenceStore.shared

    init() {
        isEnabled = store.value(Bool.self, for: Key.isEnabled) ?? true
        let mode = UnsandboxedPlatform.isActive ? .system : store.value(BackgroundMode.self, for: Key.mode) ?? .system
        self.mode = mode == .system && !BackgroundAssertion.isSupported ? .location : mode
    }
}

enum BackgroundMode: String, Codable {
    case system
    case location
}
