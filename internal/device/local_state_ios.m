//go:build ios && cgo

#import "local_state_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <notify.h>
#include <stdlib.h>
#include <string.h>

extern void goSwiptLocalNotify(uintptr_t handle, char *name);

// MKBGetDeviceLockState answers 0 unlocked, 1 locked, 2 locking and 3 disabled, when no passcode is set.
bool swipt_local_locked(void) {
    static int (*getLockState)(CFDictionaryRef);
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *keyBag = dlopen("/System/Library/PrivateFrameworks/MobileKeyBag.framework/MobileKeyBag", RTLD_NOW);
        getLockState = (int (*)(CFDictionaryRef))dlsym(keyBag, "MKBGetDeviceLockState");
    });
    int state = getLockState(NULL);
    return state == 1 || state == 2;
}

@interface SWLocalNotifyObserver : NSObject
@end

@implementation SWLocalNotifyObserver {
@public
    dispatch_queue_t _queue;
    NSMutableArray<NSNumber *> *_tokens;
}
@end

static void cancelTokens(SWLocalNotifyObserver *observer) {
    for (NSNumber *token in observer->_tokens) {
        notify_cancel(token.intValue);
    }
    dispatch_sync(observer->_queue, ^{});
}

void *swipt_local_notify_start(uintptr_t handle, const char *const *names, size_t count, char **out_error) {
    @autoreleasepool {
        SWLocalNotifyObserver *observer = [[SWLocalNotifyObserver alloc] init];
        observer->_queue = dispatch_queue_create("io.nekohasekai.swipt.local.notify", DISPATCH_QUEUE_SERIAL);
        observer->_tokens = [NSMutableArray arrayWithCapacity:count];
        for (size_t index = 0; index < count; index++) {
            NSData *name = [NSData dataWithBytes:names[index] length:strlen(names[index]) + 1];
            int token = 0;
            uint32_t status = notify_register_dispatch(name.bytes, &token, observer->_queue, ^(__unused int received) {
                goSwiptLocalNotify(handle, (char *)name.bytes);
            });
            if (status != NOTIFY_STATUS_OK) {
                cancelTokens(observer);
                *out_error = strdup([NSString stringWithFormat:@"observe %s: notify status %u", names[index], status].UTF8String);
                return NULL;
            }
            [observer->_tokens addObject:@(token)];
        }
        return (__bridge_retained void *)observer;
    }
}

void swipt_local_notify_stop(void *observer) {
    @autoreleasepool {
        cancelTokens((__bridge_transfer SWLocalNotifyObserver *)observer);
    }
}
