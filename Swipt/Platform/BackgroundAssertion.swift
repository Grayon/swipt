import Foundation
import ObjectiveC
import UIKit
import os

final class BackgroundAssertion {
    private(set) var isActive = false {
        didSet {
            guard isActive != oldValue else { return }
            onActiveChange?()
        }
    }

    var onActiveChange: (() -> Void)?
    var onFailure: ((any Error) -> Void)?

    nonisolated private static let logger = Logger(
        subsystem: Bundle.main.bundleIdentifier ?? "Swipt", category: "background")

    static let isSupported: Bool = {
        guard !UnsandboxedPlatform.isActive else { return true }
        do {
            try Assertion { _ in }.invalidate()
            return true
        } catch {
            BackgroundAssertion.logger.info("\(Assertion.attribute.name, privacy: .public) is unavailable: \(error, privacy: .public)")
            return false
        }
    }()

    private var assertion: Assertion?
    private var renewal: Timer?
    private var observer: (any NSObjectProtocol)?

    func start() {
        guard observer == nil else { return }
        observer = NotificationCenter.default.addObserver(
            forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.renew() }
        }
        renew()
    }

    func stop() {
        if let observer {
            NotificationCenter.default.removeObserver(observer)
        }
        observer = nil
        renewal?.invalidate()
        renewal = nil
        if let assertion {
            assertion.invalidate()
            self.assertion = nil
            UnsandboxedPlatform.removeMemoryLimit()
        }
        isActive = false
    }

    private func renew() {
        guard observer != nil else { return }
        renewal?.invalidate()
        renewal = nil
        if UnsandboxedPlatform.isActive, assertion != nil { return }
        let delay: TimeInterval?
        do {
            let next = try Assertion { [weak self] id in
                DispatchQueue.main.async { self?.invalidated(id) }
            }
            assertion?.invalidate()
            assertion = next
            isActive = true
            // UAFAssetAccess expires 300 seconds after each assertion is created (RunningBoard 24C5037i,
            // LifecyclePolicy/DomainAttributes/com.apple.UnifiedAssetFramework.plist: StartPolicy Fixed, InvalidationDuration 300).
            delay = UnsandboxedPlatform.isActive ? nil : 240
        } catch {
            Self.logger.error("Couldn't acquire the background assertion: \(error, privacy: .public)")
            isActive = false
            onFailure?(error)
            delay = 15
        }
        UnsandboxedPlatform.removeMemoryLimit()
        guard let delay else { return }
        let timer = Timer(timeInterval: delay, repeats: false) { [weak self] _ in
            MainActor.assumeIsolated { self?.renew() }
        }
        timer.tolerance = 5
        renewal = timer
        RunLoop.main.add(timer, forMode: .common)
    }

    private func invalidated(_ id: ObjectIdentifier) {
        guard let assertion, ObjectIdentifier(assertion.object) == id else { return }
        Self.logger.notice("The background assertion was invalidated")
        self.assertion = nil
        isActive = false
        renew()
    }

    private final class Assertion {
        private typealias Invalidate = @convention(c) (AnyObject, Selector) -> Void

        // com.apple.webkit/MediaPlayback grants unbounded background CPU, Jetsam band 100, Active base memory limit,
        // background GPU access, and idle-sleep prevention without an expiration timer
        // (RunningBoard 24C5037i, LifecyclePolicy/DomainAttributes/com.apple.webkit.plist).
        static let attribute: (domain: String, name: String) =
            UnsandboxedPlatform.isActive
            ? ("com.apple.webkit", "MediaPlayback") : ("com.apple.UnifiedAssetFramework", "UAFAssetAccess")

        private static let framework = dlopen(
            "/System/Library/PrivateFrameworks/RunningBoardServices.framework/RunningBoardServices",
            RTLD_NOW)
        let object: AnyObject
        private let invalidateSelector: Selector
        private let invalidateMethod: Invalidate

        init(onInvalidate: @escaping @Sendable (ObjectIdentifier) -> Void) throws {
            guard Self.framework != nil,
                let targetClass = NSClassFromString("RBSTarget"),
                let attributeClass = NSClassFromString("RBSDomainAttribute"),
                let assertionClass = NSClassFromString("RBSAssertion")
            else { throw MessageError("RunningBoardServices is unavailable") }

            typealias Target = @convention(c) (AnyObject, Selector, Int32) -> Unmanaged<AnyObject>?
            typealias Attribute =
                @convention(c) (AnyObject, Selector, AnyObject, AnyObject) -> Unmanaged<AnyObject>?
            typealias Allocate = @convention(c) (AnyObject, Selector) -> Unmanaged<AnyObject>?
            typealias Initialize =
                @convention(c) (AnyObject, Selector, AnyObject, AnyObject, AnyObject) -> Unmanaged<
                    AnyObject
                >?
            typealias InvalidationHandler = @Sendable @convention(block) (AnyObject, NSError?) -> Void
            typealias SetInvalidationHandler = @convention(c) (AnyObject, Selector, @escaping InvalidationHandler) -> Void
            typealias Acquire =
                @convention(c) (AnyObject, Selector, AutoreleasingUnsafeMutablePointer<NSError?>?) -> Bool

            let (targetSelector, targetIMP) = try Self.method(
                targetClass, "targetWithPid:", classMethod: true)
            let (attributeSelector, attributeIMP) = try Self.method(
                attributeClass, "attributeWithDomain:name:", classMethod: true)
            let (allocSelector, allocIMP) = try Self.method(assertionClass, "alloc", classMethod: true)
            let (initSelector, initIMP) = try Self.method(
                assertionClass, "initWithExplanation:target:attributes:")
            let (setInvalidationHandlerSelector, setInvalidationHandlerIMP) = try Self.method(
                assertionClass, "setInvalidationHandler:")
            let (acquireSelector, acquireIMP) = try Self.method(assertionClass, "acquireWithError:")
            let (invalidateSelector, invalidateIMP) = try Self.method(assertionClass, "invalidate")

            guard
                let target = unsafeBitCast(targetIMP, to: Target.self)(
                    targetClass as AnyObject, targetSelector, getpid())?.takeUnretainedValue(),
                let attribute = unsafeBitCast(attributeIMP, to: Attribute.self)(
                    attributeClass as AnyObject, attributeSelector,
                    Self.attribute.domain as NSString, Self.attribute.name as NSString)?
                    .takeUnretainedValue(),
                let allocated = unsafeBitCast(allocIMP, to: Allocate.self)(
                    assertionClass as AnyObject, allocSelector)?.takeUnretainedValue(),
                let object = unsafeBitCast(initIMP, to: Initialize.self)(
                    allocated, initSelector, "Swipt background service" as NSString, target,
                    [attribute] as NSArray)?.takeRetainedValue()
            else { throw MessageError("RunningBoardServices returned no assertion") }

            unsafeBitCast(setInvalidationHandlerIMP, to: SetInvalidationHandler.self)(
                object, setInvalidationHandlerSelector, { assertion, _ in onInvalidate(ObjectIdentifier(assertion)) })
            var failure: NSError?
            guard unsafeBitCast(acquireIMP, to: Acquire.self)(object, acquireSelector, &failure) else {
                throw failure ?? MessageError("RBSAssertion.acquireWithError: returned false")
            }
            self.object = object
            self.invalidateSelector = invalidateSelector
            invalidateMethod = unsafeBitCast(invalidateIMP, to: Invalidate.self)
        }

        func invalidate() {
            invalidateMethod(object, invalidateSelector)
        }

        private static func method(_ type: AnyClass, _ name: String, classMethod: Bool = false) throws
            -> (Selector, IMP)
        {
            let selector = NSSelectorFromString(name)
            let method =
                classMethod ? class_getClassMethod(type, selector) : class_getInstanceMethod(type, selector)
            guard let method else { throw MessageError("Missing \(NSStringFromClass(type)).\(name)") }
            return (selector, method_getImplementation(method))
        }
    }
}
