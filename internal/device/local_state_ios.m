//go:build ios && cgo

#import "local_state_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <notify.h>
#include <string.h>

extern void goSwiptLocalNotify(uintptr_t handle, char *name);

int32_t swipt_local_lock_state(void) {
    static int (*getLockState)(CFDictionaryRef);
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *keyBag = dlopen("/System/Library/PrivateFrameworks/MobileKeyBag.framework/MobileKeyBag", RTLD_NOW);
        getLockState = (int (*)(CFDictionaryRef))dlsym(keyBag, "MKBGetDeviceLockState");
    });
    return getLockState(NULL);
}

@interface SWLocalNotifyObserver : NSObject
@end

@implementation SWLocalNotifyObserver {
@public
    dispatch_queue_t _queue;
    NSMutableArray<NSNumber *> *_tokens;
}
@end

void *swipt_local_notify_create(void) {
    SWLocalNotifyObserver *observer = [[SWLocalNotifyObserver alloc] init];
    observer->_queue = dispatch_queue_create("io.nekohasekai.swipt.local.notify", DISPATCH_QUEUE_SERIAL);
    observer->_tokens = [NSMutableArray array];
    return (__bridge_retained void *)observer;
}

uint32_t swipt_local_notify_add(void *observer, uintptr_t handle, const char *name) {
    @autoreleasepool {
        SWLocalNotifyObserver *notifyObserver = (__bridge SWLocalNotifyObserver *)observer;
        NSData *copied = [NSData dataWithBytes:name length:strlen(name) + 1];
        int token = 0;
        uint32_t status = notify_register_dispatch(name, &token, notifyObserver->_queue, ^(__unused int received) {
            goSwiptLocalNotify(handle, (char *)copied.bytes);
        });
        if (status == NOTIFY_STATUS_OK) {
            [notifyObserver->_tokens addObject:@(token)];
        }
        return status;
    }
}

void swipt_local_notify_stop(void *observer) {
    @autoreleasepool {
        SWLocalNotifyObserver *notifyObserver = (__bridge_transfer SWLocalNotifyObserver *)observer;
        for (NSNumber *token in notifyObserver->_tokens) {
            notify_cancel(token.intValue);
        }
        dispatch_sync(notifyObserver->_queue, ^{});
    }
}
