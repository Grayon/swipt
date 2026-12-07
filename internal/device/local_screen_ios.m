//go:build ios && cgo

#import "local_screen_ios.h"

#import <Accelerate/Accelerate.h>
#import <CoreGraphics/CoreGraphics.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#import <Foundation/Foundation.h>
#import <IOSurface/IOSurfaceRef.h>
#import <ImageIO/ImageIO.h>
#import <UniformTypeIdentifiers/UniformTypeIdentifiers.h>
#import <VideoToolbox/VideoToolbox.h>
#include <libkern/OSByteOrder.h>
#include <mach/mach.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

extern void goSwiptLocalScreenDisplayChanged(uintptr_t handle);
extern void goSwiptLocalScreenFrame(uintptr_t handle, void *buffer, int64_t arrival, int32_t turns, bool changed);
extern void goSwiptLocalScreenHEVC(uintptr_t handle, void *packed, size_t length, int64_t presented, int64_t arrival, int32_t turns);
extern void goSwiptLocalScreenError(uintptr_t handle, char *message);

extern bool CARenderServerRenderDisplay(mach_port_t port, CFStringRef name, IOSurfaceRef surface, int32_t x, int32_t y);

@protocol SWLSDisplay <NSObject>
+ (NSArray *)displays;
- (unsigned int)displayId;
- (NSString *)name;
@end

static NSString *SWLSStatus(NSString *operation, OSStatus status) {
    return [NSString stringWithFormat:@"%@: OSStatus %d", operation, (int)status];
}

static NSObject<SWLSDisplay> *SWLSFindDisplay(uint32_t displayID) {
    for (NSObject<SWLSDisplay> *display in [(Class<SWLSDisplay>)NSClassFromString(@"CADisplay") displays]) {
        if ([display displayId] == displayID) {
            return display;
        }
    }
    return nil;
}

static NSString *SWLSDisplayName(uint32_t displayID) {
    return [SWLSFindDisplay(displayID) name];
}

// CADisplay posts willChange and didChange for these keys by hand, though
// automaticallyNotifiesObserversForKey: answers NO (QuartzCore, iOS 16.4 20E247
// through 27.0.1 24A446), and on iOS 16.4 20E247 it posts didChange while
// holding its own lock.
static NSArray<NSString *> *SWLSDisplayKeys(void) {
    return @[@"currentOrientation", @"currentMode", @"pointScale"];
}

@interface SWLocalDisplayWatch : NSObject
@end

@implementation SWLocalDisplayWatch {
    uintptr_t _handle;
    NSObject<SWLSDisplay> *_display;
    dispatch_queue_t _queue;
    bool _stopped;
}

- (instancetype)initWithHandle:(uintptr_t)handle display:(NSObject<SWLSDisplay> *)display {
    self = [super init];
    _handle = handle;
    _display = display;
    _queue = dispatch_queue_create("io.nekohasekai.swipt.display", DISPATCH_QUEUE_SERIAL);
    for (NSString *key in SWLSDisplayKeys()) {
        [display addObserver:self forKeyPath:key options:NSKeyValueObservingOptionInitial context:NULL];
    }
    return self;
}

- (void)observeValueForKeyPath:(NSString *)keyPath ofObject:(id)object change:(NSDictionary *)change context:(void *)context {
    dispatch_async(_queue, ^{
        if (!self->_stopped) {
            goSwiptLocalScreenDisplayChanged(self->_handle);
        }
    });
}

- (void)stop {
    for (NSString *key in SWLSDisplayKeys()) {
        [_display removeObserver:self forKeyPath:key];
    }
    dispatch_sync(_queue, ^{
        self->_stopped = true;
    });
}

@end

void *swipt_local_display_watch(uintptr_t handle, uint32_t display_id, char **out_error) {
    @autoreleasepool {
        NSObject<SWLSDisplay> *display = SWLSFindDisplay(display_id);
        if (display == nil) {
            *out_error = strdup([NSString stringWithFormat:@"find display %u", display_id].UTF8String);
            return NULL;
        }
        return (__bridge_retained void *)[[SWLocalDisplayWatch alloc] initWithHandle:handle display:display];
    }
}

void swipt_local_display_unwatch(void *pointer) {
    SWLocalDisplayWatch *watch = (__bridge_transfer SWLocalDisplayWatch *)pointer;
    [watch stop];
}

static NSData *SWLSEncodePNG(const vImage_Buffer *image) {
    CGColorSpaceRef color = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    CGDataProviderRef provider = CGDataProviderCreateWithData(NULL, image->data, image->rowBytes * image->height, NULL);
    CGImageRef picture = CGImageCreate(image->width, image->height, 8, 32, image->rowBytes, color,
        (CGBitmapInfo)kCGBitmapByteOrder32Little | (CGBitmapInfo)kCGImageAlphaNoneSkipFirst, provider, NULL, false, kCGRenderingIntentDefault);
    CGDataProviderRelease(provider);
    CGColorSpaceRelease(color);
    if (picture == NULL) {
        return nil;
    }
    NSMutableData *data = [NSMutableData data];
    bool written = false;
    CGImageDestinationRef destination = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)data, (__bridge CFStringRef)UTTypePNG.identifier, 1, NULL);
    if (destination != NULL) {
        CGImageDestinationAddImage(destination, picture, NULL);
        written = CGImageDestinationFinalize(destination);
        CFRelease(destination);
    }
    CGImageRelease(picture);
    return written ? data : nil;
}

bool swipt_local_screenshot(uint32_t display_id, int32_t width, int32_t height, int32_t turns, void **out_png, size_t *out_length, char **out_error) {
    @autoreleasepool {
        size_t rowBytes = ((size_t)width * 4 + 63) & ~(size_t)63;
        NSDictionary *properties = @{
            (__bridge NSString *)kIOSurfaceWidth: @(width),
            (__bridge NSString *)kIOSurfaceHeight: @(height),
            (__bridge NSString *)kIOSurfaceBytesPerElement: @4,
            (__bridge NSString *)kIOSurfaceBytesPerRow: @(rowBytes),
            (__bridge NSString *)kIOSurfaceAllocSize: @(rowBytes * (size_t)height),
            (__bridge NSString *)kIOSurfacePixelFormat: @(kCVPixelFormatType_32BGRA),
        };
        NSString *name = SWLSDisplayName(display_id);
        if (name == nil) {
            *out_error = strdup([NSString stringWithFormat:@"find display %u", display_id].UTF8String);
            return false;
        }
        IOSurfaceRef surface = IOSurfaceCreate((__bridge CFDictionaryRef)properties);
        if (surface == NULL) {
            *out_error = strdup([NSString stringWithFormat:@"create a %dx%d screen surface", width, height].UTF8String);
            return false;
        }
        if (!CARenderServerRenderDisplay(0, (__bridge CFStringRef)name, surface, 0, 0)) {
            CFRelease(surface);
            *out_error = strdup([NSString stringWithFormat:@"render display %@", name].UTF8String);
            return false;
        }
        IOSurfaceLock(surface, kIOSurfaceLockReadOnly, NULL);
        vImage_Buffer source = {
            .data = IOSurfaceGetBaseAddress(surface),
            .height = (vImagePixelCount)height,
            .width = (vImagePixelCount)width,
            .rowBytes = IOSurfaceGetBytesPerRow(surface),
        };
        vImage_Buffer shown = source;
        vImage_Error turned = kvImageNoError;
        if (turns != 0) {
            static const uint8_t constants[] = {kRotate0DegreesClockwise, kRotate90DegreesClockwise, kRotate180DegreesClockwise, kRotate270DegreesClockwise};
            if (turns % 2 == 1) {
                shown.width = source.height;
                shown.height = source.width;
            }
            shown.rowBytes = shown.width * 4;
            shown.data = malloc(shown.rowBytes * shown.height);
            const Pixel_8888 back = {0, 0, 0, 0};
            turned = vImageRotate90_ARGB8888(&source, &shown, constants[turns], back, kvImageNoFlags);
        }
        NSData *png = turned == kvImageNoError ? SWLSEncodePNG(&shown) : nil;
        IOSurfaceUnlock(surface, kIOSurfaceLockReadOnly, NULL);
        CFRelease(surface);
        if (shown.data != source.data) {
            free(shown.data);
        }
        if (turned != kvImageNoError) {
            *out_error = strdup([NSString stringWithFormat:@"turn the screenshot: vImage error %ld", (long)turned].UTF8String);
            return false;
        }
        if (png == nil) {
            *out_error = strdup("encode the screenshot as PNG");
            return false;
        }
        *out_png = malloc(png.length);
        memcpy(*out_png, png.bytes, png.length);
        *out_length = png.length;
        return true;
    }
}

static bool SWLSSamePixels(CVPixelBufferRef first, CVPixelBufferRef second, size_t width, size_t height) {
    if (CVPixelBufferLockBaseAddress(first, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) {
        return false;
    }
    if (CVPixelBufferLockBaseAddress(second, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) {
        CVPixelBufferUnlockBaseAddress(first, kCVPixelBufferLock_ReadOnly);
        return false;
    }
    const uint8_t *firstBase = CVPixelBufferGetBaseAddress(first);
    const uint8_t *secondBase = CVPixelBufferGetBaseAddress(second);
    size_t firstStride = CVPixelBufferGetBytesPerRow(first);
    size_t secondStride = CVPixelBufferGetBytesPerRow(second);
    bool same = firstBase != NULL && secondBase != NULL;
    for (size_t row = 0; same && row < height; row++) {
        same = memcmp(firstBase + row * firstStride, secondBase + row * secondStride, width * 4) == 0;
    }
    CVPixelBufferUnlockBaseAddress(second, kCVPixelBufferLock_ReadOnly);
    CVPixelBufferUnlockBaseAddress(first, kCVPixelBufferLock_ReadOnly);
    return same;
}

static void SWLSEncoded(void *context, void *source, OSStatus status, VTEncodeInfoFlags flags, CMSampleBufferRef sample);

static void SWLSReleaseCropped(void *source, const void *base) {
    CVPixelBufferUnlockBaseAddress((CVPixelBufferRef)source, kCVPixelBufferLock_ReadOnly);
    CVPixelBufferRelease((CVPixelBufferRef)source);
}

@interface SWLocalScreenCapture : NSObject
@property (nonatomic, readonly) dispatch_queue_t queue;
@end

@implementation SWLocalScreenCapture {
    uintptr_t _handle;
    NSString *_name;
    int32_t _width;
    int32_t _height;
    int32_t _encodedWidth;
    int32_t _encodedHeight;
    int32_t _turns;
    int64_t _epoch;
    CVPixelBufferPoolRef _pool;
    dispatch_source_t _timer;
    CVPixelBufferRef _last;
    VTCompressionSessionRef _session;
    bool _frames;
    bool _frameWanted;
    bool _keyframeWanted;
    bool _turnsChanged;
    bool _ended;
}

- (instancetype)initWithHandle:(uintptr_t)handle displayID:(uint32_t)displayID width:(int32_t)width height:(int32_t)height turns:(int32_t)turns error:(char **)error {
    self = [super init];
    _handle = handle;
    _name = SWLSDisplayName(displayID);
    if (_name == nil) {
        *error = strdup([NSString stringWithFormat:@"find display %u", displayID].UTF8String);
        return nil;
    }
    _width = width;
    _height = height;
    _turns = turns;
    _epoch = (int64_t)clock_gettime_nsec_np(CLOCK_REALTIME) - (int64_t)clock_gettime_nsec_np(CLOCK_MONOTONIC_RAW);
    _queue = dispatch_queue_create("io.nekohasekai.swipt.screen", dispatch_queue_attr_make_with_qos_class(DISPATCH_QUEUE_SERIAL, QOS_CLASS_USER_INITIATED, 0));
    NSDictionary *attributes = @{
        (__bridge NSString *)kCVPixelBufferPixelFormatTypeKey: @(kCVPixelFormatType_32BGRA),
        (__bridge NSString *)kCVPixelBufferWidthKey: @(width),
        (__bridge NSString *)kCVPixelBufferHeightKey: @(height),
        (__bridge NSString *)kCVPixelBufferBytesPerRowAlignmentKey: @64,
        (__bridge NSString *)kCVPixelBufferIOSurfacePropertiesKey: @{},
    };
    CVReturn status = CVPixelBufferPoolCreate(NULL, NULL, (__bridge CFDictionaryRef)attributes, &_pool);
    if (status != kCVReturnSuccess) {
        *error = strdup(SWLSStatus(@"create the screen buffer pool", status).UTF8String);
        return nil;
    }
    return self;
}

- (void)dealloc {
    CVPixelBufferPoolRelease(_pool);
}

- (void)startWithFrameRate:(int32_t)fps {
    uint64_t interval = NSEC_PER_SEC / (uint64_t)fps;
    _timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, _queue);
    dispatch_source_set_timer(_timer, dispatch_time(DISPATCH_TIME_NOW, 0), interval, interval / 10);
    __weak SWLocalScreenCapture *weakSelf = self;
    dispatch_source_set_event_handler(_timer, ^{
        [weakSelf capture];
    });
    dispatch_activate(_timer);
}

- (void)fail:(NSString *)message {
    if (_ended) {
        return;
    }
    _ended = true;
    dispatch_source_cancel(_timer);
    goSwiptLocalScreenError(_handle, (char *)message.UTF8String);
}

- (void)report:(NSString *)message {
    dispatch_async(_queue, ^{
        [self fail:message];
    });
}

- (void)capture {
    if (_ended) {
        return;
    }
    CVPixelBufferRef buffer = NULL;
    CVReturn created = CVPixelBufferPoolCreatePixelBuffer(NULL, _pool, &buffer);
    if (created != kCVReturnSuccess) {
        [self fail:SWLSStatus(@"take a screen buffer", created)];
        return;
    }
    if (!CARenderServerRenderDisplay(0, (__bridge CFStringRef)_name, CVPixelBufferGetIOSurface(buffer), 0, 0)) {
        CVPixelBufferRelease(buffer);
        [self fail:[NSString stringWithFormat:@"render display %@", _name]];
        return;
    }
    int64_t now = (int64_t)clock_gettime_nsec_np(CLOCK_MONOTONIC_RAW);
    bool changed = _last == NULL || !SWLSSamePixels(buffer, _last, (size_t)_width, (size_t)_height);
    if (changed) {
        if (_last != NULL) {
            CVPixelBufferRelease(_last);
        }
        _last = buffer;
    } else {
        CVPixelBufferRelease(buffer);
    }
    changed = changed || _turnsChanged;
    _turnsChanged = false;
    if (_frames && (changed || _frameWanted)) {
        _frameWanted = false;
        goSwiptLocalScreenFrame(_handle, _last, now + _epoch, _turns, changed);
    }
    if (_session != NULL && (changed || _keyframeWanted)) {
        NSDictionary *options = _keyframeWanted ? @{(__bridge NSString *)kVTEncodeFrameOptionKey_ForceKeyFrame: @YES} : nil;
        _keyframeWanted = false;
        CVPixelBufferRef encoded = [self encodedBuffer];
        if (encoded == NULL) {
            [self fail:@"crop the screen for its encoder"];
            return;
        }
        OSStatus status = VTCompressionSessionEncodeFrame(_session, encoded, CMTimeMake(now, 1000000000), kCMTimeInvalid, (__bridge CFDictionaryRef)options, (void *)(intptr_t)_turns, NULL);
        CVPixelBufferRelease(encoded);
        if (status != noErr) {
            [self fail:SWLSStatus(@"encode the screen", status)];
        }
    }
}

- (CVPixelBufferRef)encodedBuffer CF_RETURNS_RETAINED {
    if (_encodedWidth == _width && _encodedHeight == _height) {
        return CVPixelBufferRetain(_last);
    }
    CVPixelBufferLockBaseAddress(_last, kCVPixelBufferLock_ReadOnly);
    CVPixelBufferRef cropped = NULL;
    CVReturn status = CVPixelBufferCreateWithBytes(NULL, (size_t)_encodedWidth, (size_t)_encodedHeight, kCVPixelFormatType_32BGRA,
        CVPixelBufferGetBaseAddress(_last), CVPixelBufferGetBytesPerRow(_last), SWLSReleaseCropped, CVPixelBufferRetain(_last), NULL, &cropped);
    if (status != kCVReturnSuccess) {
        CVPixelBufferUnlockBaseAddress(_last, kCVPixelBufferLock_ReadOnly);
        CVPixelBufferRelease(_last);
        return NULL;
    }
    return cropped;
}

- (void)setFrames:(bool)enabled {
    if (_ended) {
        return;
    }
    _frames = enabled;
    if (enabled) {
        _frameWanted = true;
        [self capture];
    }
}

- (void)setTurns:(int32_t)turns {
    if (_ended || turns == _turns) {
        return;
    }
    _turns = turns;
    _turnsChanged = true;
    _keyframeWanted = true;
    [self capture];
}

- (void)requestKeyframe {
    if (_ended || _session == NULL) {
        return;
    }
    _keyframeWanted = true;
    [self capture];
}

- (void)setEncoding:(bool)enabled width:(int32_t)width height:(int32_t)height bitrate:(uint64_t)bitrate {
    if (_ended) {
        return;
    }
    if (!enabled) {
        [self endEncoding];
        return;
    }
    if (_session == NULL) {
        VTCompressionSessionRef session = NULL;
        OSStatus status = VTCompressionSessionCreate(NULL, width, height, kCMVideoCodecType_HEVC, NULL, NULL, NULL, SWLSEncoded, (__bridge void *)self, &session);
        if (status != noErr) {
            [self fail:SWLSStatus(@"create the screen encoder", status)];
            return;
        }
        _session = session;
        _encodedWidth = width;
        _encodedHeight = height;
        NSDictionary *properties = @{
            (__bridge NSString *)kVTCompressionPropertyKey_RealTime: @YES,
            (__bridge NSString *)kVTCompressionPropertyKey_AllowFrameReordering: @NO,
            (__bridge NSString *)kVTCompressionPropertyKey_ProfileLevel: (__bridge NSString *)kVTProfileLevel_HEVC_Main_AutoLevel,
        };
        status = VTSessionSetProperties(_session, (__bridge CFDictionaryRef)properties);
        if (status == noErr) {
            status = VTCompressionSessionPrepareToEncodeFrames(_session);
        }
        if (status != noErr) {
            [self fail:SWLSStatus(@"configure the screen encoder", status)];
            return;
        }
    }
    OSStatus status = VTSessionSetProperty(_session, kVTCompressionPropertyKey_AverageBitRate, (__bridge CFNumberRef)@(bitrate));
    if (status != noErr) {
        [self fail:SWLSStatus(@"set the screen encoder's bit rate", status)];
        return;
    }
    _keyframeWanted = true;
    [self capture];
}

- (void)endEncoding {
    if (_session == NULL) {
        return;
    }
    VTCompressionSessionCompleteFrames(_session, kCMTimeInvalid);
    VTCompressionSessionInvalidate(_session);
    CFRelease(_session);
    _session = NULL;
}

- (void)stop {
    _ended = true;
    dispatch_source_cancel(_timer);
    [self endEncoding];
    if (_last != NULL) {
        CVPixelBufferRelease(_last);
        _last = NULL;
    }
}

- (void)deliverSample:(CMSampleBufferRef)sample turns:(int32_t)turns {
    CMVideoFormatDescriptionRef format = CMSampleBufferGetFormatDescription(sample);
    CMBlockBufferRef block = CMSampleBufferGetDataBuffer(sample);
    bool keyframe = true;
    CFArrayRef attachments = CMSampleBufferGetSampleAttachmentsArray(sample, false);
    if (attachments != NULL && CFArrayGetCount(attachments) > 0) {
        CFDictionaryRef attachment = CFArrayGetValueAtIndex(attachments, 0);
        CFBooleanRef notSync = NULL;
        keyframe = !(CFDictionaryGetValueIfPresent(attachment, kCMSampleAttachmentKey_NotSync, (const void **)&notSync) && CFBooleanGetValue(notSync));
    }
    size_t sets = 0;
    size_t length = CMBlockBufferGetDataLength(block);
    size_t total = length;
    if (keyframe) {
        OSStatus status = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(format, 0, NULL, NULL, &sets, NULL);
        if (status != noErr) {
            [self report:SWLSStatus(@"read the screen encoder's parameter sets", status)];
            return;
        }
        for (size_t index = 0; index < sets; index++) {
            size_t size = 0;
            status = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(format, index, NULL, &size, NULL, NULL);
            if (status != noErr) {
                [self report:SWLSStatus(@"read the screen encoder's parameter sets", status)];
                return;
            }
            total += 4 + size;
        }
    }
    uint8_t *packed = malloc(total);
    size_t offset = 0;
    for (size_t index = 0; index < sets; index++) {
        const uint8_t *set = NULL;
        size_t size = 0;
        CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(format, index, &set, &size, NULL, NULL);
        OSWriteBigInt32(packed, offset, (uint32_t)size);
        memcpy(packed + offset + 4, set, size);
        offset += 4 + size;
    }
    OSStatus copied = CMBlockBufferCopyDataBytes(block, 0, length, packed + offset);
    if (copied != kCMBlockBufferNoErr) {
        free(packed);
        [self report:SWLSStatus(@"read the encoded screen", copied)];
        return;
    }
    int64_t presented = CMTimeConvertScale(CMSampleBufferGetPresentationTimeStamp(sample), 1000000000, kCMTimeRoundingMethod_RoundHalfAwayFromZero).value;
    goSwiptLocalScreenHEVC(_handle, packed, total, presented, presented + _epoch, turns);
    free(packed);
}

@end

static void SWLSEncoded(void *context, void *source, OSStatus status, VTEncodeInfoFlags flags, CMSampleBufferRef sample) {
    SWLocalScreenCapture *capture = (__bridge SWLocalScreenCapture *)context;
    if (status != noErr) {
        [capture report:SWLSStatus(@"encode the screen", status)];
        return;
    }
    if (sample == NULL || (flags & kVTEncodeInfo_FrameDropped) != 0) {
        return;
    }
    [capture deliverSample:sample turns:(int32_t)(intptr_t)source];
}

void *swipt_local_screen_start(uintptr_t handle, uint32_t display_id, int32_t width, int32_t height, int32_t turns, int32_t fps, char **out_error) {
    @autoreleasepool {
        SWLocalScreenCapture *capture = [[SWLocalScreenCapture alloc] initWithHandle:handle displayID:display_id width:width height:height turns:turns error:out_error];
        if (capture == nil) {
            return NULL;
        }
        [capture startWithFrameRate:fps];
        return (__bridge_retained void *)capture;
    }
}

void swipt_local_screen_set_frames(void *pointer, bool enabled) {
    SWLocalScreenCapture *capture = (__bridge SWLocalScreenCapture *)pointer;
    dispatch_async(capture.queue, ^{
        [capture setFrames:enabled];
    });
}

void swipt_local_screen_set_encoding(void *pointer, bool enabled, int32_t width, int32_t height, uint64_t bitrate) {
    SWLocalScreenCapture *capture = (__bridge SWLocalScreenCapture *)pointer;
    dispatch_async(capture.queue, ^{
        [capture setEncoding:enabled width:width height:height bitrate:bitrate];
    });
}

void swipt_local_screen_set_turns(void *pointer, int32_t turns) {
    SWLocalScreenCapture *capture = (__bridge SWLocalScreenCapture *)pointer;
    dispatch_async(capture.queue, ^{
        [capture setTurns:turns];
    });
}

void swipt_local_screen_request_keyframe(void *pointer) {
    SWLocalScreenCapture *capture = (__bridge SWLocalScreenCapture *)pointer;
    dispatch_async(capture.queue, ^{
        [capture requestKeyframe];
    });
}

void swipt_local_screen_stop(void *pointer) {
    SWLocalScreenCapture *capture = (__bridge_transfer SWLocalScreenCapture *)pointer;
    dispatch_sync(capture.queue, ^{
        [capture stop];
    });
}

void swipt_local_screen_retain(void *buffer) {
    CVPixelBufferRetain((CVPixelBufferRef)buffer);
}
