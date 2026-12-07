//go:build ios && cgo

#import "local_info_ios.h"

#import <Foundation/Foundation.h>
#import <TargetConditionals.h>
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>

@protocol SWCADisplayMode <NSObject>
- (uint32_t)width;
- (uint32_t)height;
@end

@protocol SWCADisplay <NSObject>
- (uint32_t)displayId;
- (NSString *)uniqueId;
- (BOOL)isExternal;
- (id<SWCADisplayMode>)currentMode;
- (CGSize)nativeSize;
- (NSString *)currentOrientation;
- (int32_t)pointScale;
@end

@protocol SWCADisplayClass <NSObject>
- (NSArray<id<SWCADisplay>> *)displays;
- (id<SWCADisplay>)mainDisplay;
@end

extern CFTypeRef SecTaskCreateFromSelf(CFAllocatorRef allocator);
extern CFTypeRef SecTaskCopyValueForEntitlement(CFTypeRef task, CFStringRef entitlement, CFErrorRef *error);

bool swipt_local_available(void) {
#if TARGET_OS_SIMULATOR
    return false;
#else
    static bool available;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        CFTypeRef task = SecTaskCreateFromSelf(kCFAllocatorDefault);
        CFTypeRef value = SecTaskCopyValueForEntitlement(task, CFSTR("com.apple.private.security.no-sandbox"), NULL);
        available = value == kCFBooleanTrue;
        if (value) {
            CFRelease(value);
        }
        CFRelease(task);
    });
    return available;
#endif
}

static id gestaltAnswer(NSString *key) {
    static CFTypeRef (*copyAnswer)(CFStringRef, CFDictionaryRef);
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        copyAnswer = (CFTypeRef (*)(CFStringRef, CFDictionaryRef))dlsym(RTLD_DEFAULT, "MGCopyAnswer");
    });
    return CFBridgingRelease(copyAnswer((__bridge CFStringRef)key, NULL));
}

static char *copyString(NSString *value) {
    return value == nil ? NULL : strdup(value.UTF8String);
}

void swipt_local_device_info_read(swipt_local_device_info *out) {
    @autoreleasepool {
        out->udid = copyString(gestaltAnswer(@"UniqueDeviceID"));
        out->product_type = copyString(gestaltAnswer(@"ProductType"));
        out->os_version = copyString(gestaltAnswer(@"ProductVersion"));
        out->build_version = copyString(gestaltAnswer(@"BuildVersion"));
        out->device_class = copyString(gestaltAnswer(@"DeviceClass"));
        out->ecid = [gestaltAnswer(@"UniqueChipID") unsignedLongLongValue];
    }
}

void swipt_local_device_info_free(swipt_local_device_info *info) {
    free(info->udid);
    free(info->product_type);
    free(info->os_version);
    free(info->build_version);
    free(info->device_class);
}

char *swipt_local_device_name(void) {
    @autoreleasepool {
        return copyString(gestaltAnswer(@"UserAssignedDeviceName"));
    }
}

char *swipt_local_language(void) {
    @autoreleasepool {
        NSArray *languages = CFBridgingRelease(CFPreferencesCopyValue(CFSTR("AppleLanguages"), kCFPreferencesAnyApplication, kCFPreferencesCurrentUser, kCFPreferencesAnyHost));
        return copyString(languages.firstObject);
    }
}

char *swipt_local_timezone(void) {
    @autoreleasepool {
        [NSTimeZone resetSystemTimeZone];
        return copyString(NSTimeZone.systemTimeZone.name);
    }
}

void swipt_local_displays(swipt_local_display_info **out, size_t *count) {
    @autoreleasepool {
        id<SWCADisplayClass> displayClass = (id<SWCADisplayClass>)NSClassFromString(@"CADisplay");
        uint32_t mainID = [displayClass mainDisplay].displayId;
        NSArray<id<SWCADisplay>> *displays = [displayClass displays];
        swipt_local_display_info *list = calloc(displays.count, sizeof(swipt_local_display_info));
        [displays enumerateObjectsUsingBlock:^(id<SWCADisplay> display, NSUInteger index, BOOL *stop) {
            swipt_local_display_info *info = &list[index];
            info->id = display.displayId;
            info->unique_id = copyString(display.uniqueId);
            info->primary = display.displayId == mainID;
            info->integrated = !display.isExternal;
            info->width = (int32_t)display.currentMode.width;
            info->height = (int32_t)display.currentMode.height;
            info->native_width = (int32_t)display.nativeSize.width;
            info->native_height = (int32_t)display.nativeSize.height;
            info->orientation = copyString(display.currentOrientation);
            info->point_scale = display.pointScale;
        }];
        *out = list;
        *count = displays.count;
    }
}

void swipt_local_displays_free(swipt_local_display_info *list, size_t count) {
    for (size_t index = 0; index < count; index++) {
        free(list[index].unique_id);
        free(list[index].orientation);
    }
    free(list);
}
