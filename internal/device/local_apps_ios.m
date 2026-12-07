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

extern void goSwiptLocalRBSUpdate(uintptr_t handle, int32_t pid, char *bundle_id, uint8_t task_state, bool visible);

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
- (BOOL)isInstalled;
- (id<SWLSApplicationRecord>)correspondingApplicationRecord;
@end

@protocol SWLSApplicationProxyClass <NSObject>
- (id<SWLSApplicationProxy>)applicationProxyForIdentifier:(NSString *)identifier;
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

// RBSProcessStateDescriptor.values 0x1 selects taskState, and the visibility
// endowment is FBSSceneVisibilityEndowmentNamespace (iOS 17.3.1 21D61
// RunningBoardServices, DVTInstrumentsFoundation).
static const NSUInteger kStateValuesTaskState = 0x1;
static NSString *const kVisibilityNamespace = @"com.apple.frontboard.visibility";
static const uint8_t kTaskStateNone = 1;
static const uint8_t kTaskStateRunning = 2;

// SpringBoard wraps a refused launch in FBSOpenApplicationServiceErrorDomain 1
// with the FBSOpenApplicationErrorDomain cause under NSUnderlyingErrorKey,
// where 3 is Security, given for an untrusted profile, an invalid signature
// or inadequate entitlements alike, and 4 is NotFound (iOS 17.3.1 21D61
// FrontBoardServices, SpringBoard).
static NSString *const kOpenApplicationErrorDomain = @"FBSOpenApplicationErrorDomain";
static const NSInteger kOpenApplicationSecurity = 3;
static const NSInteger kOpenApplicationNotFound = 4;

static const int64_t kTerminationWait = NSEC_PER_SEC;
static const useconds_t kTerminationPoll = 10000;

static Class sWorkspaceClass;
static Class sApplicationProxyClass;
static Class sPredicateClass;
static Class sStateClass;
static Class sDescriptorClass;
static Class sMonitorClass;
static Class sOpenOptionsClass;
static Class sOpenServiceClass;
static CFDataRef (*sCopyIconPNG)(CFStringRef);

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

static char *failureCause(NSString *operation, NSError *cause) {
    return strdup((cause == nil ? operation : [NSString stringWithFormat:@"%@: %@", operation, errorMessageOf(cause)]).UTF8String);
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

static bool loadServices(char **out_error) {
    static bool ready;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *runningBoard = dlopen("/System/Library/PrivateFrameworks/RunningBoardServices.framework/RunningBoardServices", RTLD_NOW);
        void *frontBoard = dlopen("/System/Library/PrivateFrameworks/FrontBoardServices.framework/FrontBoardServices", RTLD_NOW);
        void *springBoard = dlopen("/System/Library/PrivateFrameworks/SpringBoardServices.framework/SpringBoardServices", RTLD_NOW);
        if (!runningBoard || !frontBoard || !springBoard) {
            return;
        }
        sCopyIconPNG = (CFDataRef (*)(CFStringRef))dlsym(springBoard, "SBSCopyIconImagePNGDataForDisplayIdentifier");
        sWorkspaceClass = NSClassFromString(@"LSApplicationWorkspace");
        sApplicationProxyClass = NSClassFromString(@"LSApplicationProxy");
        sPredicateClass = NSClassFromString(@"RBSProcessPredicate");
        sStateClass = NSClassFromString(@"RBSProcessState");
        sDescriptorClass = NSClassFromString(@"RBSProcessStateDescriptor");
        sMonitorClass = NSClassFromString(@"RBSProcessMonitor");
        sOpenOptionsClass = NSClassFromString(@"FBSOpenApplicationOptions");
        sOpenServiceClass = NSClassFromString(@"FBSOpenApplicationService");
        ready = sWorkspaceClass != Nil && sApplicationProxyClass != Nil && sPredicateClass != Nil && sStateClass != Nil &&
                sDescriptorClass != Nil && sMonitorClass != Nil && sOpenOptionsClass != Nil && sOpenServiceClass != Nil;
    });
    if (!ready) {
        *out_error = strdup("apps: the LaunchServices, RunningBoard and FrontBoard services are unavailable");
    }
    return ready;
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

static NSArray<id<SWRBSProcessState>> *processStates(int32_t pid, char **out_error) {
    NSError *error = nil;
    NSArray<id<SWRBSProcessState>> *states =
        [(id<SWRBSProcessStateClass>)sStateClass statesForPredicate:applicationPredicate(pid) withDescriptor:visibilityDescriptor() error:&error];
    if (states == nil) {
        *out_error = failureCause(@"apps: read the process states", error);
    }
    return states;
}

swipt_local_apps_status swipt_local_list_apps(swipt_local_app **out, size_t *count, char **out_error) {
    *out = NULL;
    *count = 0;
    *out_error = NULL;
    if (!loadServices(out_error)) {
        return SWIPT_LOCAL_APPS_FAILED;
    }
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
    return SWIPT_LOCAL_APPS_OK;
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

swipt_local_apps_status swipt_local_app_icon(const char *bundle_id, void **out_png, size_t *out_len, char **out_error) {
    *out_png = NULL;
    *out_len = 0;
    *out_error = NULL;
    if (!loadServices(out_error)) {
        return SWIPT_LOCAL_APPS_FAILED;
    }
    @autoreleasepool {
        NSString *bundleID = @(bundle_id);
        // SpringBoard answers an unknown bundle ID with the generic app icon
        // (iOS 17.3.1 21D61).
        if (![[(id<SWLSApplicationProxyClass>)sApplicationProxyClass applicationProxyForIdentifier:bundleID] isInstalled]) {
            *out_error = strdup([NSString stringWithFormat:@"apps: no app with the bundle ID %@ is installed", bundleID].UTF8String);
            return SWIPT_LOCAL_APPS_NOT_FOUND;
        }
        NSData *png = CFBridgingRelease(sCopyIconPNG((__bridge CFStringRef)bundleID));
        if (png.length == 0) {
            *out_error = strdup([NSString stringWithFormat:@"apps: no icon for %@", bundleID].UTF8String);
            return SWIPT_LOCAL_APPS_FAILED;
        }
        *out_png = malloc(png.length);
        memcpy(*out_png, png.bytes, png.length);
        *out_len = png.length;
    }
    return SWIPT_LOCAL_APPS_OK;
}

static bool terminateApplication(NSString *bundleID, char **out_error) {
    NSArray<id<SWRBSProcessState>> *states = processStates(0, out_error);
    if (states == nil) {
        return false;
    }
    NSMutableSet<NSNumber *> *killed = [NSMutableSet set];
    for (id<SWRBSProcessState> state in states) {
        id<SWRBSProcessHandle> process = state.process;
        if (state.taskState < kTaskStateRunning || ![process.bundle.identifier isEqualToString:bundleID]) {
            continue;
        }
        if (kill(process.pid, SIGKILL) != 0 && errno != ESRCH) {
            *out_error = strdup([NSString stringWithFormat:@"apps: terminate %@ pid %d: %s", bundleID, process.pid, strerror(errno)].UTF8String);
            return false;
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
    return true;
}

swipt_local_apps_status swipt_local_launch_app(
    const char *bundle_id,
    const char *payload_url,
    bool restart,
    bool animated,
    double timeout,
    char **out_error
) {
    *out_error = NULL;
    if (!loadServices(out_error)) {
        return SWIPT_LOCAL_APPS_FAILED;
    }
    @autoreleasepool {
        NSString *bundleID = @(bundle_id);
        uint64_t started = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
        // FrontBoardServices reads __PayloadURL as an NSURL, and SpringBoard
        // reads SBSOpenApplicationOptionKeyLaunchWithoutAnimation,
        // __LaunchWithoutAnimation, as an NSNumber (iOS 17.3.1 21D61).
        NSMutableDictionary<NSString *, id> *values = [NSMutableDictionary dictionary];
        if (payload_url != NULL) {
            NSURL *url = [NSURL URLWithString:@(payload_url)];
            if (url == nil) {
                *out_error = strdup([NSString stringWithFormat:@"apps: launch %@: invalid URL %s", bundleID, payload_url].UTF8String);
                return SWIPT_LOCAL_APPS_INVALID;
            }
            values[@"__PayloadURL"] = url;
        }
        if (!animated) {
            values[@"__LaunchWithoutAnimation"] = @YES;
        }
        if (restart && !terminateApplication(bundleID, out_error)) {
            return SWIPT_LOCAL_APPS_FAILED;
        }
        id options = [(id<SWFBSOpenApplicationOptionsClass>)sOpenOptionsClass optionsWithDictionary:values];
        id<SWFBSOpenApplicationService> service = [(id<SWFBSOpenApplicationServiceClass>)sOpenServiceClass serviceWithDefaultShellEndpoint];
        dispatch_semaphore_t done = dispatch_semaphore_create(0);
        __block NSError *failure = nil;
        [service openApplication:bundleID
                     withOptions:options
                      completion:^(__unused id process, NSError *error) {
                          failure = error;
                          dispatch_semaphore_signal(done);
                      }];
        int64_t remaining = (int64_t)(timeout * NSEC_PER_SEC) - (int64_t)(clock_gettime_nsec_np(CLOCK_UPTIME_RAW) - started);
        if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, remaining)) != 0) {
            *out_error = strdup([NSString stringWithFormat:@"apps: launch %@: FrontBoard did not answer", bundleID].UTF8String);
            return SWIPT_LOCAL_APPS_TIMEOUT;
        }
        if (failure == nil) {
            return SWIPT_LOCAL_APPS_OK;
        }
        *out_error = failureCause([NSString stringWithFormat:@"apps: launch %@", bundleID], failure);
        if (errorCausedBy(failure, kOpenApplicationErrorDomain, kOpenApplicationSecurity)) {
            return SWIPT_LOCAL_APPS_UNTRUSTED;
        }
        if (errorCausedBy(failure, kOpenApplicationErrorDomain, kOpenApplicationNotFound)) {
            return SWIPT_LOCAL_APPS_NOT_FOUND;
        }
        return SWIPT_LOCAL_APPS_FAILED;
    }
}

swipt_local_apps_status swipt_local_rbs_snapshot(int32_t pid, swipt_local_rbs_process **out, size_t *count, char **out_error) {
    *out = NULL;
    *count = 0;
    *out_error = NULL;
    if (!loadServices(out_error)) {
        return SWIPT_LOCAL_APPS_FAILED;
    }
    @autoreleasepool {
        NSArray<id<SWRBSProcessState>> *states = processStates(pid, out_error);
        if (states == nil) {
            return SWIPT_LOCAL_APPS_FAILED;
        }
        swipt_local_rbs_process *list = calloc(states.count, sizeof(swipt_local_rbs_process));
        size_t listed = 0;
        for (id<SWRBSProcessState> state in states) {
            id<SWRBSProcessHandle> process = state.process;
            list[listed++] = (swipt_local_rbs_process){
                .pid = process.pid,
                .bundle_id = copyString(process.bundle.identifier),
                .task_state = state.taskState,
                .visible = [state.endowmentNamespaces containsObject:kVisibilityNamespace],
            };
        }
        *out = list;
        *count = listed;
    }
    return SWIPT_LOCAL_APPS_OK;
}

void swipt_local_rbs_snapshot_free(swipt_local_rbs_process *list, size_t count) {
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

void *swipt_local_rbs_watch_start(uintptr_t handle, char **out_error) {
    *out_error = NULL;
    if (!loadServices(out_error)) {
        return NULL;
    }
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
                uint8_t taskState = state == nil ? kTaskStateNone : state.taskState;
                bool visible = [state.endowmentNamespaces containsObject:kVisibilityNamespace];
                NSString *bundleID = process.bundle.identifier ?: @"";
                os_unfair_lock_lock(&watch->lock);
                if (!watch->stopped) {
                    goSwiptLocalRBSUpdate(watch->handle, process.pid, (char *)bundleID.UTF8String, taskState, visible);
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
        if (watch.monitor == nil) {
            *out_error = strdup("apps: monitor the application processes");
            return NULL;
        }
        return (void *)CFBridgingRetain(watch);
    }
}

void swipt_local_rbs_watch_stop(void *monitor) {
    @autoreleasepool {
        SWLocalProcessWatch *watch = CFBridgingRelease(monitor);
        os_unfair_lock_lock(&watch->lock);
        watch->stopped = true;
        os_unfair_lock_unlock(&watch->lock);
        [watch.monitor invalidate];
        watch.monitor = nil;
    }
}
