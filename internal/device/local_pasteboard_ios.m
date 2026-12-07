//go:build ios && cgo

#import "local_pasteboard_ios.h"

#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>
#include <stdlib.h>
#include <string.h>

static NSArray<NSString *> *stringsOf(const char *const *values, size_t count) {
    NSMutableArray<NSString *> *strings = [NSMutableArray arrayWithCapacity:count];
    for (size_t i = 0; i < count; i++) {
        [strings addObject:@(values[i])];
    }
    return strings;
}

static void appendData(swipt_local_pb_item *item, UIPasteboard *pasteboard, NSString *type, NSIndexSet *itemSet) {
    NSData *data = [pasteboard dataForPasteboardType:type inItemSet:itemSet].firstObject;
    if (![data isKindOfClass:[NSData class]] || data.length == 0) {
        return;
    }
    void *bytes = malloc(data.length);
    memcpy(bytes, data.bytes, data.length);
    item->data_types[item->data_count] = strdup(type.UTF8String);
    item->data[item->data_count] = bytes;
    item->data_lengths[item->data_count] = data.length;
    item->data_count++;
}

int64_t swipt_local_pb_change_count(void) {
    return UIPasteboard.generalPasteboard.changeCount;
}

void swipt_local_pb_read(
    const char *const *text_types,
    size_t text_count,
    const char *const *image_types,
    size_t image_count,
    swipt_local_pb_snapshot *out
) {
    @autoreleasepool {
        UIPasteboard *pasteboard = UIPasteboard.generalPasteboard;
        NSArray<NSString *> *textTypes = stringsOf(text_types, text_count);
        NSArray<NSString *> *imageTypes = stringsOf(image_types, image_count);
        out->change_count = pasteboard.changeCount;
        NSArray<NSArray<NSString *> *> *itemTypes = [pasteboard pasteboardTypesForItemSet:nil];
        out->count = itemTypes.count;
        out->items = calloc(itemTypes.count, sizeof(swipt_local_pb_item));
        for (NSUInteger index = 0; index < itemTypes.count; index++) {
            NSArray<NSString *> *types = itemTypes[index];
            swipt_local_pb_item *item = &out->items[index];
            item->type_count = types.count;
            item->types = calloc(types.count, sizeof(char *));
            for (NSUInteger typeIndex = 0; typeIndex < types.count; typeIndex++) {
                item->types[typeIndex] = strdup(types[typeIndex].UTF8String);
            }
            size_t capacity = text_count + 1;
            item->data_types = calloc(capacity, sizeof(char *));
            item->data = calloc(capacity, sizeof(void *));
            item->data_lengths = calloc(capacity, sizeof(size_t));
            NSIndexSet *itemSet = [NSIndexSet indexSetWithIndex:index];
            for (NSString *type in textTypes) {
                if ([types containsObject:type]) {
                    appendData(item, pasteboard, type, itemSet);
                }
            }
            for (NSString *type in imageTypes) {
                if ([types containsObject:type]) {
                    appendData(item, pasteboard, type, itemSet);
                    break;
                }
            }
        }
    }
}

void swipt_local_pb_snapshot_free(swipt_local_pb_snapshot *snapshot) {
    for (size_t i = 0; i < snapshot->count; i++) {
        swipt_local_pb_item *item = &snapshot->items[i];
        for (size_t j = 0; j < item->type_count; j++) {
            free(item->types[j]);
        }
        for (size_t j = 0; j < item->data_count; j++) {
            free(item->data_types[j]);
            free(item->data[j]);
        }
        free(item->types);
        free(item->data_types);
        free(item->data);
        free(item->data_lengths);
    }
    free(snapshot->items);
}

int64_t swipt_local_pb_write(const char *const *types, size_t type_count, const void *data, size_t length) {
    @autoreleasepool {
        UIPasteboard *pasteboard = UIPasteboard.generalPasteboard;
        NSArray<NSDictionary<NSString *, id> *> *items = @[];
        if (type_count > 0) {
            NSData *value = [NSData dataWithBytes:data length:length];
            NSMutableDictionary<NSString *, id> *item = [NSMutableDictionary dictionaryWithCapacity:type_count];
            for (NSString *type in stringsOf(types, type_count)) {
                item[type] = value;
            }
            items = @[item];
        }
        [pasteboard setItems:items options:@{UIPasteboardOptionLocalOnly: @YES}];
        return pasteboard.changeCount;
    }
}
