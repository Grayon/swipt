//go:build ios && cgo

#import "local_hid_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <mach/mach_time.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

extern void goSwiptLocalKeyboardAttached(uintptr_t handle);

typedef struct __IOHIDEvent *IOHIDEventRef;
typedef struct __IOHIDEventSystemClient *IOHIDEventSystemClientRef;
typedef struct __IOHIDServiceClient *IOHIDServiceClientRef;
typedef struct __IOHIDUserDevice *IOHIDUserDeviceRef;
typedef void (*IOHIDServiceClientCallback)(void *target, void *refcon, IOHIDServiceClientRef service);
typedef double IOHIDFloat;
typedef uint32_t IOOptionBits;

enum {
    kIOHIDEventTypeDigitizer = 11,
    kIOHIDDigitizerTransducerTypeHand = 3,
    kIOHIDDigitizerEventRange = 1 << 0,
    kIOHIDDigitizerEventTouch = 1 << 1,
    kIOHIDDigitizerEventPosition = 1 << 2,
    kIOHIDDigitizerEventSwipeLocked = 1 << 18,
    kIOHIDDigitizerEventSwipeUp = 1 << 24,
    kIOHIDDigitizerEventSwipeDown = 1 << 25,
    kIOHIDDigitizerEventSwipeLeft = 1 << 26,
    kIOHIDDigitizerEventSwipeRight = 1 << 27,
    kIOHIDEventFieldIsBuiltIn = 4,
    kIOHIDEventFieldDigitizerIsDisplayIntegrated = (kIOHIDEventTypeDigitizer << 16) | 25,
    kIOHIDEventSystemClientTypeMonitor = 1,
};

static IOHIDEventSystemClientRef (*sClientCreate)(CFAllocatorRef);
static void (*sClientDispatchEvent)(IOHIDEventSystemClientRef, IOHIDEventRef);
static IOHIDEventRef (*sCreateDigitizerEvent)(CFAllocatorRef, uint64_t, uint32_t, uint32_t, uint32_t, uint32_t, uint32_t,
    IOHIDFloat, IOHIDFloat, IOHIDFloat, IOHIDFloat, IOHIDFloat, Boolean, Boolean, IOOptionBits);
static IOHIDEventRef (*sCreateDigitizerFingerEvent)(CFAllocatorRef, uint64_t, uint32_t, uint32_t, uint32_t,
    IOHIDFloat, IOHIDFloat, IOHIDFloat, IOHIDFloat, IOHIDFloat, Boolean, Boolean, IOOptionBits);
static IOHIDEventRef (*sCreateKeyboardEvent)(CFAllocatorRef, uint64_t, uint32_t, uint32_t, Boolean, IOOptionBits);
static void (*sAppendEvent)(IOHIDEventRef, IOHIDEventRef, IOOptionBits);
static void (*sSetIntegerValue)(IOHIDEventRef, uint32_t, CFIndex);
static void (*sSetSenderID)(IOHIDEventRef, uint64_t);
static IOHIDEventSystemClientRef (*sClientCreateWithType)(CFAllocatorRef, int32_t, CFDictionaryRef);
static void (*sClientRegisterDeviceMatchingCallback)(IOHIDEventSystemClientRef, IOHIDServiceClientCallback, void *, void *);
static void (*sClientSetDispatchQueue)(IOHIDEventSystemClientRef, dispatch_queue_t);
static void (*sClientSetCancelHandler)(IOHIDEventSystemClientRef, dispatch_block_t);
static void (*sClientActivate)(IOHIDEventSystemClientRef);
static void (*sClientCancel)(IOHIDEventSystemClientRef);
static CFTypeRef (*sServiceClientCopyProperty)(IOHIDServiceClientRef, CFStringRef);
static IOHIDUserDeviceRef (*sUserDeviceCreate)(CFAllocatorRef, CFDictionaryRef, IOOptionBits);
static int32_t (*sUserDeviceHandleReport)(IOHIDUserDeviceRef, uint64_t, const uint8_t *, CFIndex);

static IOHIDEventSystemClientRef sClient;

// The touchscreen's sender ID.
static const uint64_t kSenderID = 0x8000000817319372ULL;

static void initialize(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *iokit = dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", RTLD_NOW);
        sClientCreate = (__typeof__(sClientCreate))dlsym(iokit, "IOHIDEventSystemClientCreate");
        sClientDispatchEvent = (__typeof__(sClientDispatchEvent))dlsym(iokit, "IOHIDEventSystemClientDispatchEvent");
        sCreateDigitizerEvent = (__typeof__(sCreateDigitizerEvent))dlsym(iokit, "IOHIDEventCreateDigitizerEvent");
        sCreateDigitizerFingerEvent = (__typeof__(sCreateDigitizerFingerEvent))dlsym(iokit, "IOHIDEventCreateDigitizerFingerEvent");
        sCreateKeyboardEvent = (__typeof__(sCreateKeyboardEvent))dlsym(iokit, "IOHIDEventCreateKeyboardEvent");
        sAppendEvent = (__typeof__(sAppendEvent))dlsym(iokit, "IOHIDEventAppendEvent");
        sSetIntegerValue = (__typeof__(sSetIntegerValue))dlsym(iokit, "IOHIDEventSetIntegerValue");
        sSetSenderID = (__typeof__(sSetSenderID))dlsym(iokit, "IOHIDEventSetSenderID");
        sClientCreateWithType = (__typeof__(sClientCreateWithType))dlsym(iokit, "IOHIDEventSystemClientCreateWithType");
        sClientRegisterDeviceMatchingCallback =
            (__typeof__(sClientRegisterDeviceMatchingCallback))dlsym(iokit, "IOHIDEventSystemClientRegisterDeviceMatchingCallback");
        sClientSetDispatchQueue = (__typeof__(sClientSetDispatchQueue))dlsym(iokit, "IOHIDEventSystemClientSetDispatchQueue");
        sClientSetCancelHandler = (__typeof__(sClientSetCancelHandler))dlsym(iokit, "IOHIDEventSystemClientSetCancelHandler");
        sClientActivate = (__typeof__(sClientActivate))dlsym(iokit, "IOHIDEventSystemClientActivate");
        sClientCancel = (__typeof__(sClientCancel))dlsym(iokit, "IOHIDEventSystemClientCancel");
        sServiceClientCopyProperty = (__typeof__(sServiceClientCopyProperty))dlsym(iokit, "IOHIDServiceClientCopyProperty");
        sUserDeviceCreate = (__typeof__(sUserDeviceCreate))dlsym(iokit, "IOHIDUserDeviceCreateWithProperties");
        sUserDeviceHandleReport = (__typeof__(sUserDeviceHandleReport))dlsym(iokit, "IOHIDUserDeviceHandleReportWithTimeStamp");
        sClient = sClientCreate(kCFAllocatorDefault);
    });
}

static void dispatchEvent(IOHIDEventRef event) {
    sSetSenderID(event, kSenderID);
    sClientDispatchEvent(sClient, event);
    CFRelease(event);
}

static uint32_t fingerMask(uint32_t phase) {
    return phase == SWIPT_LOCAL_TOUCH_MOVED ? kIOHIDDigitizerEventPosition : kIOHIDDigitizerEventRange | kIOHIDDigitizerEventTouch;
}

// dtuhidd marks an Indigo edge swipe by setting swipeLocked and the inward swipe direction on the root and first finger
// of every frame of the touch (DDI 27B5028f dtuhidd 0x10003e3e8..0x10003e55c), and UIKit reads the edge from the masks
// of the digitizer children (24A446 UIKitCore _UIEventHasEdgePendingOrLocked, _UIEventHIDTouchEdgeTypeForHIDEvent).
static uint32_t edgeMask(uint32_t edge) {
    switch (edge) {
    case 1:
        return kIOHIDDigitizerEventSwipeLocked | kIOHIDDigitizerEventSwipeDown;
    case 2:
        return kIOHIDDigitizerEventSwipeLocked | kIOHIDDigitizerEventSwipeRight;
    case 3:
        return kIOHIDDigitizerEventSwipeLocked | kIOHIDDigitizerEventSwipeUp;
    case 4:
        return kIOHIDDigitizerEventSwipeLocked | kIOHIDDigitizerEventSwipeLeft;
    default:
        return 0;
    }
}

void swipt_local_hid_send_touches(const swipt_local_touch_point *points, size_t count, uint32_t edge) {
    initialize();
    uint64_t timestamp = mach_absolute_time();
    uint32_t swipe = edgeMask(edge);
    uint32_t handMask = swipe;
    Boolean touching = false;
    for (size_t index = 0; index < count; index++) {
        handMask |= fingerMask(points[index].phase);
        if (points[index].phase != SWIPT_LOCAL_TOUCH_ENDED) {
            touching = true;
        }
    }
    IOHIDEventRef hand = sCreateDigitizerEvent(kCFAllocatorDefault, timestamp, kIOHIDDigitizerTransducerTypeHand, 0, 0, handMask, 0,
        0, 0, 0, 0, 0, touching, touching, 0);
    sSetIntegerValue(hand, kIOHIDEventFieldDigitizerIsDisplayIntegrated, 1);
    for (size_t index = 0; index < count; index++) {
        const swipt_local_touch_point *point = &points[index];
        Boolean fingerTouching = point->phase != SWIPT_LOCAL_TOUCH_ENDED;
        IOHIDEventRef finger = sCreateDigitizerFingerEvent(kCFAllocatorDefault, timestamp, (uint32_t)index + 1, (uint32_t)index + 2,
            fingerMask(point->phase) | (index == 0 ? swipe : 0), point->x, point->y, 0, 0, 0, fingerTouching, fingerTouching, 0);
        sSetIntegerValue(finger, kIOHIDEventFieldDigitizerIsDisplayIntegrated, 1);
        sAppendEvent(hand, finger, 0);
        CFRelease(finger);
    }
    dispatchEvent(hand);
}

void swipt_local_hid_send_key(uint16_t usage_page, uint16_t usage, bool down) {
    initialize();
    IOHIDEventRef event = sCreateKeyboardEvent(kCFAllocatorDefault, mach_absolute_time(), usage_page, usage, down, 0);
    sSetIntegerValue(event, kIOHIDEventFieldIsBuiltIn, 1);
    dispatchEvent(event);
}

static const uint8_t kHardwareKeyboardDescriptor[] = {
    0x05, 0x01, 0x09, 0x06, 0xa1, 0x01, 0x05, 0x07, 0x19, 0x00, 0x29, 0xe7, 0x15, 0x00, 0x25, 0x01,
    0x75, 0x01, 0x96, 0xe8, 0x00, 0x81, 0x02, 0xc0,
};

static const uint8_t kSoftwareKeyboardDescriptor[] = {
    0x05, 0x0c, 0x09, 0x01, 0xa1, 0x01, 0x05, 0x07, 0x19, 0x00, 0x29, 0xe7, 0x15, 0x00, 0x25, 0x01,
    0x75, 0x01, 0x96, 0xe8, 0x00, 0x81, 0x02, 0xc0,
};

@interface SWLocalKeyboard : NSObject
@end

@implementation SWLocalKeyboard {
@public
    IOHIDUserDeviceRef _device;
    IOHIDEventSystemClientRef _client;
    dispatch_queue_t _queue;
    NSString *_serial;
    uintptr_t _handle;
    BOOL _matching;
}
@end

static void stopMatching(SWLocalKeyboard *keyboard) {
    if (keyboard->_matching) {
        keyboard->_matching = NO;
        sClientCancel(keyboard->_client);
    }
}

static void keyboardMatched(void *target, void *refcon, IOHIDServiceClientRef service) {
    SWLocalKeyboard *keyboard = (__bridge SWLocalKeyboard *)target;
    if (!keyboard->_matching) {
        return;
    }
    id serial = (__bridge_transfer id)sServiceClientCopyProperty(service, CFSTR("SerialNumber"));
    if ([keyboard->_serial isEqual:serial]) {
        stopMatching(keyboard);
        goSwiptLocalKeyboardAttached(keyboard->_handle);
    }
}

void *swipt_local_keyboard_create(
    uintptr_t handle,
    bool hardware,
    uint32_t vendor_id,
    uint32_t product_id,
    const char *product,
    const char *manufacturer,
    char **out_error
) {
    @autoreleasepool {
        initialize();
        static atomic_uint_fast64_t created;
        SWLocalKeyboard *keyboard = [[SWLocalKeyboard alloc] init];
        keyboard->_handle = handle;
        keyboard->_serial = [NSString stringWithFormat:@"%d-%llu", getpid(), (unsigned long long)atomic_fetch_add(&created, 1)];
        keyboard->_queue = dispatch_queue_create("io.nekohasekai.swipt.local.keyboard", DISPATCH_QUEUE_SERIAL);
        keyboard->_client = sClientCreateWithType(kCFAllocatorDefault, kIOHIDEventSystemClientTypeMonitor, NULL);
        if (!keyboard->_client) {
            *out_error = strdup("hid: create a HID event system client to observe the keyboard");
            return NULL;
        }
        IOHIDEventSystemClientRef client = keyboard->_client;
        keyboard->_matching = YES;
        sClientRegisterDeviceMatchingCallback(client, keyboardMatched, (__bridge void *)keyboard, NULL);
        sClientSetDispatchQueue(client, keyboard->_queue);
        sClientSetCancelHandler(client, ^{
            (void)keyboard;
            CFRelease(client);
        });
        sClientActivate(client);
        NSDictionary *properties = @{
            @"ReportDescriptor" : hardware ? [NSData dataWithBytes:kHardwareKeyboardDescriptor length:sizeof(kHardwareKeyboardDescriptor)]
                                           : [NSData dataWithBytes:kSoftwareKeyboardDescriptor length:sizeof(kSoftwareKeyboardDescriptor)],
            @"VendorID" : @(vendor_id),
            @"ProductID" : @(product_id),
            @"Product" : @(product),
            @"Manufacturer" : @(manufacturer),
            @"SerialNumber" : keyboard->_serial,
            @"Transport" : @"USB",
        };
        keyboard->_device = sUserDeviceCreate(kCFAllocatorDefault, (__bridge CFDictionaryRef)properties, 0);
        if (!keyboard->_device) {
            dispatch_sync(keyboard->_queue, ^{
                stopMatching(keyboard);
            });
            *out_error = strdup("hid: create the keyboard device");
            return NULL;
        }
        return (__bridge_retained void *)keyboard;
    }
}

int32_t swipt_local_keyboard_send(void *keyboard, const uint8_t *report) {
    return sUserDeviceHandleReport(((__bridge SWLocalKeyboard *)keyboard)->_device, mach_absolute_time(), report, SWIPT_LOCAL_KEYBOARD_REPORT_SIZE);
}

void swipt_local_keyboard_close(void *pointer) {
    @autoreleasepool {
        SWLocalKeyboard *keyboard = (__bridge_transfer SWLocalKeyboard *)pointer;
        dispatch_sync(keyboard->_queue, ^{
            stopMatching(keyboard);
        });
        CFRelease(keyboard->_device);
    }
}
