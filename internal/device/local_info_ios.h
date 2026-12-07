#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct {
    char *udid;
    char *product_type;
    char *os_version;
    char *build_version;
    char *device_class;
    uint64_t ecid;
} swipt_local_device_info;

typedef struct {
    uint32_t id;
    char *unique_id;
    bool primary;
    bool integrated;
    int32_t width;
    int32_t height;
    int32_t native_width;
    int32_t native_height;
    char *orientation;
    int32_t point_scale;
} swipt_local_display_info;

bool swipt_local_available(void);
void swipt_local_device_info_read(swipt_local_device_info *out);
void swipt_local_device_info_free(swipt_local_device_info *info);
char *swipt_local_device_name(void);
char *swipt_local_language(void);
char *swipt_local_timezone(void);
void swipt_local_displays(swipt_local_display_info **out, size_t *count);
void swipt_local_displays_free(swipt_local_display_info *list, size_t count);
