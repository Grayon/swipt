//go:build ios && cgo

#import "local_apps_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <errno.h>
#include <os/lock.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

extern void goSwiptLocalLaunched(uintptr_t handle, swipt_local_apps_status status, char *failure);
extern void goSwiptLocalProcessUpdate(uintptr_t handle, int32_t pid, char *bundle_id, swipt_local_process_state state);

@protocol SWLSApplicationRecord <NSObject>
- (id)appClipMetadata;
- (NSArray<NSString *> *)appTags;
- (NSString *)shortVersionString;
- (NSString *)exactBundleVersion;
@end

@protocol SWLSApplicationProxy <NSObject>
- (NSString *)bundleIdentifier;
- (NSString *)localizedName;
- (NSURL *)bundleURL;
- (NSString *)applicationType;
- (id<SWLSApplicationRecord>)correspondingApplicationRecord;
@end

@protocol SWLSApplicationWorkspace <NSObject>
- (NSArray<id<SWLSApplicationProxy>> *)allInstalledApplications;
@end

@protocol SWLSApplicationWorkspaceClass <NSObject>
- (id<SWLSApplicationWorkspace>)defaultWorkspace;
@end

@protocol SWRBSProcessBundle <NSObject>
- (NSString *)identifier;
@end

@protocol SWRBSProcessHandle <NSObject>
- (pid_t)pid;
- (id<SWRBSProcessBundle>)bundle;
@end

@protocol SWRBSProcessState <NSObject>
- (id<SWRBSProcessHandle>)process;
- (uint8_t)taskState;
- (NSSet<NSString *> *)endowmentNamespaces;
@end

@protocol SWRBSProcessStateUpdate <NSObject>
- (id<SWRBSProcessState>)state;
- (id)exitEvent;
@end

@protocol SWRBSProcessStateDescriptor <NSObject>
- (void)setValues:(NSUInteger)values;
- (void)setEndowmentNamespaces:(NSArray<NSString *> *)namespaces;
@end

@protocol SWRBSProcessStateDescriptorClass <NSObject>
- (id<SWRBSProcessStateDescriptor>)descriptor;
@end

@protocol SWRBSProcessPredicateClass <NSObject>
- (id)predicateMatchingProcessTypeApplication;
- (id)predicateMatchingIdentifier:(id)identifier;
@end

@protocol SWRBSProcessStateClass <NSObject>
- (NSArray<id<SWRBSProcessState>> *)statesForPredicate:(id)predicate withDescriptor:(id)descriptor error:(NSError **)error;
@end

typedef void (^SWRBSUpdateHandler)(id monitor, id<SWRBSProcessHandle> process, id<SWRBSProcessStateUpdate> update);

@protocol SWRBSProcessMonitorConfiguring <NSObject>
- (void)setPredicates:(NSArray *)predicates;
- (void)setStateDescriptor:(id)descriptor;
- (void)setUpdateHandler:(SWRBSUpdateHandler)handler;
@end

@protocol SWRBSProcessMonitor <NSObject>
- (void)invalidate;
@end

@protocol SWRBSProcessMonitorClass <NSObject>
- (id<SWRBSProcessMonitor>)monitorWithConfiguration:(void (^)(id<SWRBSProcessMonitorConfiguring> config))configuration;
@end

@protocol SWFBSOpenApplicationOptionsClass <NSObject>
- (id)optionsWithDictionary:(NSDictionary *)dictionary;
@end

@protocol SWFBSOpenApplicationService <NSObject>
- (void)openApplication:(NSString *)bundleIdentifier withOptions:(id)options completion:(void (^)(id process, NSError *error))completion;
@end

@protocol SWFBSOpenApplicationServiceClass <NSObject>
- (id<SWFBSOpenApplicationService>)serviceWithDefaultShellEndpoint;
@end

// RBSProcessStateDescriptor.values 0x1 selects taskState. RBSTaskState 2, 3
// and 4 are running, running-suspended and running-active, and DTServiceHub's
// DeviceInfo reports foregroundRunning for running-active with the
// FBSSceneVisibilityEndowmentNamespace endowment (iOS 17.3.1 21D61
// RunningBoardServices, DVTInstrumentsFoundation).
static const NSUInteger kStateValuesTaskState = 0x1;
static NSString *const kVisibilityNamespace = @"com.apple.frontboard.visibility";
enum {
    kTaskStateRunning = 2,
    kTaskStateSuspended = 3,
    kTaskStateRunningActive = 4,
};

// SpringBoard wraps a refused launch in FBSOpenApplicationServiceErrorDomain 1
// with the FBSOpenApplicationErrorDomain cause under NSUnderlyingErrorKey,
// where 3 is Security, given for an untrusted profile, an invalid signature
// or inadequate entitlements alike (iOS 17.3.1 21D61 FrontBoardServices,
// SpringBoard).
static NSString *const kOpenApplicationErrorDomain = @"FBSOpenApplicationErrorDomain";
static const NSInteger kOpenApplicationSecurity = 3;

static const int64_t kTerminationWait = NSEC_PER_SEC;
static const useconds_t kTerminationPoll = 10000;

static Class sWorkspaceClass;
static Class sPredicateClass;
static Class sStateClass;
static Class sDescriptorClass;
static Class sMonitorClass;
static Class sOpenOptionsClass;
static Class sOpenServiceClass;
static CFDataRef (*sCopyIconPNG)(CFStringRef);

static void loadServices(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        dlopen("/System/Library/PrivateFrameworks/RunningBoardServices.framework/RunningBoardServices", RTLD_NOW);
        dlopen("/System/Library/PrivateFrameworks/FrontBoardServices.framework/FrontBoardServices", RTLD_NOW);
        void *springBoard = dlopen("/System/Library/PrivateFrameworks/SpringBoardServices.framework/SpringBoardServices", RTLD_NOW);
        sCopyIconPNG = (CFDataRef (*)(CFStringRef))dlsym(springBoard, "SBSCopyIconImagePNGDataForDisplayIdentifier");
        sWorkspaceClass = NSClassFromString(@"LSApplicationWorkspace");
        sPredicateClass = NSClassFromString(@"RBSProcessPredicate");
        sStateClass = NSClassFromString(@"RBSProcessState");
        sDescriptorClass = NSClassFromString(@"RBSProcessStateDescriptor");
        sMonitorClass = NSClassFromString(@"RBSProcessMonitor");
        sOpenOptionsClass = NSClassFromString(@"FBSOpenApplicationOptions");
        sOpenServiceClass = NSClassFromString(@"FBSOpenApplicationService");
    });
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
    NSString *message = details.count == 0 ? identity : [NSString stringWithFormat:@"%@ (%@)", [details componentsJoinedByString:@": "], identity];
    NSError *underlying = error.userInfo[NSUnderlyingErrorKey];
    return underlying == nil ? message : [NSString stringWithFormat:@"%@: %@", message, errorMessageOf(underlying)];
}

static char *copyString(NSString *string) {
    return strdup(string.UTF8String ?: "");
}

static bool errorCausedBy(NSError *error, NSString *domain, NSInteger code) {
    for (; error != nil; error = error.userInfo[NSUnderlyingErrorKey]) {
        if ([error.domain isEqualToString:domain] && error.code == code) {
            return true;
        }
    }
    return false;
}

static swipt_local_process_state processStateOf(id<SWRBSProcessState> state) {
    switch (state.taskState) {
    case kTaskStateRunning:
        return SWIPT_LOCAL_PROCESS_RUNNING;
    case kTaskStateSuspended:
        return SWIPT_LOCAL_PROCESS_SUSPENDED;
    case kTaskStateRunningActive:
        return [state.endowmentNamespaces containsObject:kVisibilityNamespace] ? SWIPT_LOCAL_PROCESS_FOREGROUND : SWIPT_LOCAL_PROCESS_RUNNING;
    }
    return SWIPT_LOCAL_PROCESS_EXITED;
}

static id<SWRBSProcessStateDescriptor> visibilityDescriptor(void) {
    id<SWRBSProcessStateDescriptor> descriptor = [(id<SWRBSProcessStateDescriptorClass>)sDescriptorClass descriptor];
    [descriptor setValues:kStateValuesTaskState];
    [descriptor setEndowmentNamespaces:@[ kVisibilityNamespace ]];
    return descriptor;
}

static id applicationPredicate(int32_t pid) {
    id<SWRBSProcessPredicateClass> predicates = (id<SWRBSProcessPredicateClass>)sPredicateClass;
    return pid > 0 ? [predicates predicateMatchingIdentifier:@(pid)] : [predicates predicateMatchingProcessTypeApplication];
}

static NSArray<id<SWRBSProcessState>> *processStates(int32_t pid, NSError **error) {
    return [(id<SWRBSProcessStateClass>)sStateClass statesForPredicate:applicationPredicate(pid) withDescriptor:visibilityDescriptor() error:error];
}

void swipt_local_list_apps(swipt_local_app **out, size_t *count) {
    loadServices();
    @autoreleasepool {
        NSArray<id<SWLSApplicationProxy>> *proxies =
            [[(id<SWLSApplicationWorkspaceClass>)sWorkspaceClass defaultWorkspace] allInstalledApplications];
        swipt_local_app *list = calloc(proxies.count, sizeof(swipt_local_app));
        size_t listed = 0;
        // CoreDevice's listapps without hidden, internal apps or App Clips
        // leaves out a record with appClipMetadata, the hidden or
        // SBInternalAppTag tag, or the Internal install type (DDI 27B52
        // dtappserviced).
        for (id<SWLSApplicationProxy> proxy in proxies) {
            id<SWLSApplicationRecord> record = proxy.correspondingApplicationRecord;
            NSArray<NSString *> *tags = record.appTags;
            if (record.appClipMetadata != nil || [tags containsObject:@"hidden"] ||
                [tags containsObject:@"SBInternalAppTag"] || [proxy.applicationType isEqualToString:@"Internal"]) {
                continue;
            }
            list[listed++] = (swipt_local_app){
                .bundle_id = copyString(proxy.bundleIdentifier),
                .name = copyString(proxy.localizedName),
                .path = copyString(proxy.bundleURL.path),
                .version = copyString(record.shortVersionString),
                .bundle_version = copyString(record.exactBundleVersion),
            };
        }
        *out = list;
        *count = listed;
    }
}

void swipt_local_apps_free(swipt_local_app *list, size_t count) {
    for (size_t index = 0; index < count; index++) {
        free(list[index].bundle_id);
        free(list[index].name);
        free(list[index].path);
        free(list[index].version);
        free(list[index].bundle_version);
    }
    free(list);
}

void *swipt_local_app_icon(const char *bundle_id, size_t *out_len) {
    loadServices();
    @autoreleasepool {
        NSData *png = CFBridgingRelease(sCopyIconPNG((__bridge CFStringRef) @(bundle_id)));
        if (png.length == 0) {
            return NULL;
        }
        void *data = malloc(png.length);
        memcpy(data, png.bytes, png.length);
        *out_len = png.length;
        return data;
    }
}

static void finishLaunch(uintptr_t handle, swipt_local_apps_status status, NSString *failure) {
    goSwiptLocalLaunched(handle, status, failure == nil ? NULL : strdup(failure.UTF8String));
}

static void openApplication(NSString *bundleID, NSDictionary<NSString *, id> *values, uintptr_t handle) {
    id options = [(id<SWFBSOpenApplicationOptionsClass>)sOpenOptionsClass optionsWithDictionary:values];
    [[(id<SWFBSOpenApplicationServiceClass>)sOpenServiceClass serviceWithDefaultShellEndpoint]
        openApplication:bundleID
            withOptions:options
             completion:^(__unused id process, NSError *error) {
                 if (error == nil) {
                     finishLaunch(handle, SWIPT_LOCAL_APPS_OK, nil);
                     return;
                 }
                 NSString *failure = [NSString stringWithFormat:@"apps: launch %@: %@", bundleID, errorMessageOf(error)];
                 bool untrusted = errorCausedBy(error, kOpenApplicationErrorDomain, kOpenApplicationSecurity);
                 finishLaunch(handle, untrusted ? SWIPT_LOCAL_APPS_UNTRUSTED : SWIPT_LOCAL_APPS_FAILED, failure);
             }];
}

static NSString *terminateApplication(NSString *bundleID) {
    NSError *error = nil;
    NSArray<id<SWRBSProcessState>> *states = processStates(0, &error);
    if (states == nil) {
        return [NSString stringWithFormat:@"apps: read the process states: %@", errorMessageOf(error)];
    }
    NSMutableSet<NSNumber *> *killed = [NSMutableSet set];
    for (id<SWRBSProcessState> state in states) {
        id<SWRBSProcessHandle> process = state.process;
        if (processStateOf(state) == SWIPT_LOCAL_PROCESS_EXITED || ![process.bundle.identifier isEqualToString:bundleID]) {
            continue;
        }
        if (kill(process.pid, SIGKILL) != 0 && errno != ESRCH) {
            return [NSString stringWithFormat:@"apps: terminate %@ pid %d: %s", bundleID, process.pid, strerror(errno)];
        }
        [killed addObject:@(process.pid)];
    }
    uint64_t deadline = clock_gettime_nsec_np(CLOCK_UPTIME_RAW) + kTerminationWait;
    while (killed.count > 0 && clock_gettime_nsec_np(CLOCK_UPTIME_RAW) < deadline) {
        for (NSNumber *pid in killed.allObjects) {
            if (kill(pid.intValue, 0) != 0 && errno == ESRCH) {
                [killed removeObject:pid];
            }
        }
        if (killed.count > 0) {
            usleep(kTerminationPoll);
        }
    }
    return nil;
}

void swipt_local_launch_app(const char *bundle_id, const char *payload_url, bool restart, bool animated, uintptr_t handle) {
    loadServices();
    @autoreleasepool {
        NSString *bundleID = @(bundle_id);
        // FrontBoardServices reads __PayloadURL as an NSURL, and SpringBoard
        // reads SBSOpenApplicationOptionKeyLaunchWithoutAnimation,
        // __LaunchWithoutAnimation, as an NSNumber (iOS 17.3.1 21D61).
        NSMutableDictionary<NSString *, id> *values = [NSMutableDictionary dictionary];
        if (payload_url != NULL) {
            NSURL *url = [NSURL URLWithString:@(payload_url)];
            if (url == nil) {
                finishLaunch(handle, SWIPT_LOCAL_APPS_INVALID, [NSString stringWithFormat:@"apps: launch %@: invalid URL %s", bundleID, payload_url]);
                return;
            }
            values[@"__PayloadURL"] = url;
        }
        if (!animated) {
            values[@"__LaunchWithoutAnimation"] = @YES;
        }
        if (restart) {
            NSString *failure = terminateApplication(bundleID);
            if (failure != nil) {
                finishLaunch(handle, SWIPT_LOCAL_APPS_FAILED, failure);
                return;
            }
        }
        openApplication(bundleID, values, handle);
    }
}

swipt_local_apps_status swipt_local_process_snapshot(int32_t pid, swipt_local_process **out, size_t *count, char **out_error) {
    loadServices();
    @autoreleasepool {
        NSError *error = nil;
        NSArray<id<SWRBSProcessState>> *states = processStates(pid, &error);
        if (states == nil) {
            *out_error = strdup([NSString stringWithFormat:@"apps: read the process states: %@", errorMessageOf(error)].UTF8String);
            return SWIPT_LOCAL_APPS_FAILED;
        }
        swipt_local_process *list = calloc(states.count, sizeof(swipt_local_process));
        size_t listed = 0;
        for (id<SWRBSProcessState> state in states) {
            swipt_local_process_state processState = processStateOf(state);
            if (processState == SWIPT_LOCAL_PROCESS_EXITED) {
                continue;
            }
            list[listed++] = (swipt_local_process){
                .pid = state.process.pid,
                .bundle_id = copyString(state.process.bundle.identifier),
                .state = processState,
            };
        }
        *out = list;
        *count = listed;
    }
    return SWIPT_LOCAL_APPS_OK;
}

void swipt_local_process_snapshot_free(swipt_local_process *list, size_t count) {
    for (size_t index = 0; index < count; index++) {
        free(list[index].bundle_id);
    }
    free(list);
}

@interface SWLocalProcessWatch : NSObject {
  @public
    os_unfair_lock lock;
    uintptr_t handle;
    bool stopped;
}
@property(nonatomic, strong) id<SWRBSProcessMonitor> monitor;
@end

@implementation SWLocalProcessWatch
@end

void *swipt_local_process_watch_start(uintptr_t handle) {
    loadServices();
    @autoreleasepool {
        SWLocalProcessWatch *watch = [SWLocalProcessWatch new];
        watch->lock = OS_UNFAIR_LOCK_INIT;
        watch->handle = handle;
        id predicate = applicationPredicate(0);
        id<SWRBSProcessStateDescriptor> descriptor = visibilityDescriptor();
        SWRBSUpdateHandler handler = ^(__unused id monitor, id<SWRBSProcessHandle> process, id<SWRBSProcessStateUpdate> update) {
            @autoreleasepool {
                id<SWRBSProcessState> state = update.state;
                if (state == nil && update.exitEvent == nil) {
                    return;
                }
                os_unfair_lock_lock(&watch->lock);
                if (!watch->stopped) {
                    goSwiptLocalProcessUpdate(watch->handle, process.pid, (char *)(process.bundle.identifier ?: @"").UTF8String, processStateOf(state));
                }
                os_unfair_lock_unlock(&watch->lock);
            }
        };
        // RunningBoard serves a monitor of every application only to a
        // client with com.apple.runningboard.process-state,
        // com.apple.assertiond.app-state-monitor or
        // com.apple.multitasking.termination (iOS 17.3.1 21D61 runningboardd).
        watch.monitor = [(id<SWRBSProcessMonitorClass>)sMonitorClass monitorWithConfiguration:^(id<SWRBSProcessMonitorConfiguring> config) {
            [config setPredicates:@[ predicate ]];
            [config setStateDescriptor:descriptor];
            [config setUpdateHandler:handler];
        }];
        return (void *)CFBridgingRetain(watch);
    }
}

void swipt_local_process_watch_stop(void *pointer) {
    @autoreleasepool {
        SWLocalProcessWatch *watch = CFBridgingRelease(pointer);
        os_unfair_lock_lock(&watch->lock);
        watch->stopped = true;
        os_unfair_lock_unlock(&watch->lock);
        [watch.monitor invalidate];
    }
}
