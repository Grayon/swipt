#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

enum {
    SWIPT_LOCAL_TOUCH_BEGAN = 0,
    SWIPT_LOCAL_TOUCH_MOVED = 1,
    SWIPT_LOCAL_TOUCH_ENDED = 2,
};

enum {
    SWIPT_LOCAL_KEYBOARD_REPORT_SIZE = 29,
};

typedef struct {
    double x;
    double y;
    uint32_t phase;
} swipt_local_touch_point;

void swipt_local_hid_send_touches(const swipt_local_touch_point *points, size_t count, uint32_t edge);
void swipt_local_hid_send_key(uint16_t usage_page, uint16_t usage, bool down);

void *swipt_local_keyboard_create(
    uintptr_t handle,
    bool hardware,
    uint32_t vendor_id,
    uint32_t product_id,
    const char *product,
    const char *manufacturer,
    char **out_error
);
int32_t swipt_local_keyboard_send(void *keyboard, const uint8_t *report);
void swipt_local_keyboard_close(void *keyboard);
