//go:build ios && cgo

#import "local_ios.h"

#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

extern void goSwiptAXNotification(uint64_t notification, int32_t pid);

@protocol SWAXPPlatformTranslator <NSObject>
- (void)setSystemAppElement:(id)element;
@end

@protocol SWAXPTranslatorResponse <NSObject>
- (id)resultData;
- (uint64_t)error;
@end

@protocol SWAXPTranslatorRequest <NSObject>
- (uint64_t)requestType;
@end

@protocol SWAXPTranslationObject <NSObject>
- (int32_t)pid;
@end

@protocol SWAXPTranslator <NSObject>
- (id<SWAXPPlatformTranslator>)platformTranslator;
- (void)setRuntimeDelegate:(id)delegate;
- (id<SWAXPTranslatorResponse>)processTranslatorRequest:(id)request;
@end

@protocol SWAXPTranslatorClass <NSObject>
- (id<SWAXPTranslator>)sharedInstance;
@end

@protocol SWAXPTranslatorRequestClass <NSObject>
- (NSSet<Class> *)allowedDecodableClasses;
@end

static Class sTranslatorClass;
static Class sRequestClass;
static Class sTranslationObjectClass;
static CFTypeRef sSystemWide;

static Boolean (*sApplicationEnabled)(void);
static void (*sSetApplicationEnabled)(Boolean);
static Boolean (*sAutomationEnabled)(void);
static void (*sSetAutomationEnabled)(Boolean);
static int (*sSetMessagingTimeout)(CFTypeRef, float);
static void (*sPushMainThreadCallbacks)(void);
static void (*sPopMainThreadCallbacks)(void);

enum {
    kSwitchApplication = 1 << 0,
    kSwitchAutomation = 1 << 1,
};

static uint8_t sTurnedOn;

@interface SWAXRuntimeDelegate : NSObject
@end

@implementation SWAXRuntimeDelegate

// __axEventHandler dispatches notifications to [[AXPTranslator sharedInstance] runtimeDelegate]
// via handleNotification:data:associatedObject: (21H16 AccessibilityPlatformTranslation
// 0x214cac6ec..0x214cac7cc, 0x214cb4d98..0x214cb4ddc).
- (void)handleNotification:(uint64_t)notification data:(id)data associatedObject:(id)associatedObject {
    if (notification == 0) {
        return;
    }
    int32_t pid = 0;
    if ([associatedObject isKindOfClass:sTranslationObjectClass]) {
        pid = [(id<SWAXPTranslationObject>)associatedObject pid];
    } else if ([data isKindOfClass:sTranslationObjectClass]) {
        pid = [(id<SWAXPTranslationObject>)data pid];
    }
    goSwiptAXNotification(notification, pid);
}

@end

// -[AXPTranslator_iOS _enableAccessibilityBridgeRuntime] asserts it is not on the main queue,
// dispatches AXObserver registration onto the main queue, and waits on its semaphore
// (21H16 AccessibilityPlatformTranslation 0x214cacd08..0x214cacd60).
static dispatch_queue_t axQueue(void) {
    static dispatch_queue_t queue;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        queue = dispatch_queue_create("io.nekohasekai.swipt.ax", DISPATCH_QUEUE_SERIAL);
    });
    return queue;
}

static NSString *errorMessageOf(NSError *error) {
    NSMutableArray<NSString *> *details = [NSMutableArray array];
    for (NSString *detail in @[
        error.userInfo[NSLocalizedDescriptionKey] ?: @"",
        error.userInfo[NSLocalizedFailureReasonErrorKey] ?: @"",
        error.userInfo[NSDebugDescriptionErrorKey] ?: @""
    ]) {
        if (detail.length > 0 && ![details containsObject:detail]) {
            [details addObject:detail];
        }
    }
    NSString *identity = [NSString stringWithFormat:@"%@ %ld", error.domain, (long)error.code];
    return details.count == 0 ? identity : [NSString stringWithFormat:@"%@ (%@)", [details componentsJoinedByString:@": "], identity];
}

static char *failureCause(NSString *operation, NSError *cause) {
    return strdup((cause == nil ? operation : [NSString stringWithFormat:@"%@: %@", operation, errorMessageOf(cause)]).UTF8String);
}

static NSString *switchesMarkerPath(void) {
    NSURL *library = [NSFileManager.defaultManager URLsForDirectory:NSLibraryDirectory inDomains:NSUserDomainMask].firstObject;
    return [library URLByAppendingPathComponent:@"SwiptAccessibilitySwitches"].path;
}

static void loadSwitches(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *accessibility = dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW);
        sApplicationEnabled = (Boolean (*)(void))dlsym(accessibility, "_AXSApplicationAccessibilityEnabled");
        sSetApplicationEnabled = (void (*)(Boolean))dlsym(accessibility, "_AXSApplicationAccessibilitySetEnabled");
        sAutomationEnabled = (Boolean (*)(void))dlsym(accessibility, "_AXSAutomationEnabled");
        sSetAutomationEnabled = (void (*)(Boolean))dlsym(accessibility, "_AXSSetAutomationEnabled");
    });
}

__attribute__((constructor)) static void restoreAbandonedSwitches(void) {
    @autoreleasepool {
        NSString *path = switchesMarkerPath();
        NSData *marker = [NSData dataWithContentsOfFile:path];
        if (marker.length == 0) {
            return;
        }
        loadSwitches();
        uint8_t switches = ((const uint8_t *)marker.bytes)[0];
        if (switches & kSwitchAutomation) {
            sSetAutomationEnabled(false);
        }
        if (switches & kSwitchApplication) {
            sSetApplicationEnabled(false);
        }
        [NSFileManager.defaultManager removeItemAtPath:path error:nil];
    }
}

static BOOL enableSwitches(char **out_error) {
    uint8_t switches = 0;
    if (!sApplicationEnabled()) {
        switches |= kSwitchApplication;
    }
    if (!sAutomationEnabled()) {
        switches |= kSwitchAutomation;
    }
    if (switches == 0) {
        return NO;
    }
    uint8_t marker = sTurnedOn | switches;
    NSError *error = nil;
    NSData *data = [NSData dataWithBytes:&marker length:sizeof(marker)];
    if (![data writeToFile:switchesMarkerPath() options:NSDataWritingAtomic error:&error]) {
        *out_error = failureCause(@"accessibility: save the switch state for recovery", error);
        return NO;
    }
    sTurnedOn = marker;
    if (switches & kSwitchApplication) {
        sSetApplicationEnabled(true);
    }
    if (switches & kSwitchAutomation) {
        sSetAutomationEnabled(true);
    }
    return YES;
}

static void prepareRuntime(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        loadSwitches();
        void *axRuntime = dlopen("/System/Library/PrivateFrameworks/AXRuntime.framework/AXRuntime", RTLD_NOW);
        dlopen("/System/Library/PrivateFrameworks/AccessibilityPlatformTranslation.framework/AccessibilityPlatformTranslation", RTLD_NOW);
        CFTypeRef (*createSystemWide)(void) = (CFTypeRef (*)(void))dlsym(axRuntime, "AXUIElementCreateSystemWide");
        sSetMessagingTimeout = (int (*)(CFTypeRef, float))dlsym(axRuntime, "AXUIElementSetMessagingTimeout");
        sSystemWide = createSystemWide();
        sPushMainThreadCallbacks = (void (*)(void))dlsym(axRuntime, "_AXShouldDispatchNonMainThreadCallbacksOnMainThreadPushReason");
        sPopMainThreadCallbacks = (void (*)(void))dlsym(axRuntime, "_AXShouldDispatchNonMainThreadCallbacksOnMainThreadPopReason");
        sTranslatorClass = NSClassFromString(@"AXPTranslator");
        sRequestClass = NSClassFromString(@"AXPTranslatorRequest");
        sTranslationObjectClass = NSClassFromString(@"AXPTranslationObject");
    });
}

static const useconds_t kBundleLoadWait = 400000;

static const uint64_t kRequestFrontmost = 4;
static const uint64_t kRequestHitTest = 6;
static const uint64_t kErrorCannotComplete = 5;
// AXRuntime's messaging timeout (24A446 AccessibilityPlatformTranslation 0x24fe47d48).
static const uint64_t kErrorTimedOut = 10;

// AXRuntime serves requests for this process's own elements in-process and raises
// "AXRuntime Thread Error" off the main thread unless a reason is pushed, in which case it runs
// the callback on the main queue and waits; AXElementFetcher brackets its background fetches with
// the same pair (21H16 AXRuntime 0x1b9dc62c4..0x1b9dc62e8, 0x1b9dc6e28, 0x1b9df35ac..0x1b9df35ec).
static id<SWAXPTranslatorResponse> processRequest(id<SWAXPTranslator> translator, id request) {
    sPushMainThreadCallbacks();
    id<SWAXPTranslatorResponse> response = [translator processTranslatorRequest:request];
    sPopMainThreadCallbacks();
    return response;
}

bool swipt_ax_process_request(
    const void *bytes,
    size_t length,
    double timeout,
    void **out_bytes,
    size_t *out_length,
    char **out_error
) {
    *out_bytes = NULL;
    *out_length = 0;
    *out_error = NULL;
    uint64_t deadline = clock_gettime_nsec_np(CLOCK_UPTIME_RAW) + (uint64_t)(timeout * NSEC_PER_SEC);
    __block NSData *encoded = nil;
    __block char *failure = NULL;
    dispatch_sync(axQueue(), ^{
        @autoreleasepool {
            prepareRuntime();
            if (enableSwitches(&failure)) {
                usleep(kBundleLoadWait);
            } else if (failure != NULL) {
                return;
            }
            // AXUIElementSetMessagingTimeout on the system-wide element sets AXRuntime's
            // process-wide messaging timeout, in seconds (24A446 AXRuntime
            // 0x18f830eec..0x18f830f60, 0x18f871300..0x18f871318).
            int status = sSetMessagingTimeout(sSystemWide, (float)timeout);
            if (status != 0) {
                failure = strdup([NSString stringWithFormat:@"accessibility: set the messaging timeout: error %d", status].UTF8String);
                return;
            }
            NSData *input = [NSData dataWithBytesNoCopy:(void *)bytes length:length freeWhenDone:NO];
            NSSet<Class> *classes = [(id<SWAXPTranslatorRequestClass>)sRequestClass allowedDecodableClasses];
            NSError *error = nil;
            id request = [NSKeyedUnarchiver unarchivedObjectOfClasses:classes fromData:input error:&error];
            if (request == nil) {
                failure = failureCause(@"accessibility: decode translator request", error);
                return;
            }
            id<SWAXPTranslator> translator = [(id<SWAXPTranslatorClass>)sTranslatorClass sharedInstance];
            static SWAXRuntimeDelegate *delegate;
            static dispatch_once_t once;
            dispatch_once(&once, ^{
                delegate = [SWAXRuntimeDelegate new];
                [translator setRuntimeDelegate:delegate];
            });
            uint64_t requestType = [(id<SWAXPTranslatorRequest>)request requestType];
            __block id<SWAXPTranslatorResponse> response = processRequest(translator, request);
            // A hit-test landing on this process's own window is served in-process, and AXRuntime
            // answers -25204, which AXPTranslator reports as error 5, before reaching UIKit unless
            // CFRunLoopGetCurrent() is CFRunLoopGetMain() (21D61 AXRuntime 0x1b894f39c, 0x1b894f5b8,
            // 0x1b894f428; 24A446 AXRuntime 0x18f82fa5c, 0x18f82fd50, 0x18f82fad0; 21D61
            // AccessibilityPlatformTranslation 0x20e866cac..0x20e866cb8).
            if (requestType == kRequestHitTest && [response error] == kErrorCannotComplete &&
                clock_gettime_nsec_np(CLOCK_UPTIME_RAW) < deadline) {
                dispatch_sync(dispatch_get_main_queue(), ^{
                    if (UIApplication.sharedApplication.applicationState != UIApplicationStateBackground) {
                        response = processRequest(translator, request);
                    }
                });
            }
            // -[AXPTranslator_iOS systemAppElement] caches SpringBoard's element across resprings
            // until setSystemAppElement:nil clears it (21H16 AccessibilityPlatformTranslation
            // 0x214cb33d8..0x214cb3488, 0x214cb4658).
            if (requestType == kRequestFrontmost && [response error] != kErrorTimedOut && ([response resultData] == nil || [response error] != 0)) {
                [[translator platformTranslator] setSystemAppElement:nil];
                response = processRequest(translator, request);
            }
            error = nil;
            encoded = [NSKeyedArchiver archivedDataWithRootObject:response requiringSecureCoding:YES error:&error];
            if (encoded == nil) {
                failure = failureCause(@"accessibility: encode translator response", error);
            }
        }
    });
    if (failure != NULL) {
        *out_error = failure;
        return false;
    }
    *out_bytes = malloc(encoded.length);
    memcpy(*out_bytes, encoded.bytes, encoded.length);
    *out_length = encoded.length;
    return true;
}
