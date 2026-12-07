#pragma once

#include <stddef.h>
#include <stdint.h>

typedef struct {
    char **types;
    size_t type_count;
    char **data_types;
    void **data;
    size_t *data_lengths;
    size_t data_count;
} swipt_local_pb_item;

typedef struct {
    swipt_local_pb_item *items;
    size_t count;
    int64_t change_count;
} swipt_local_pb_snapshot;

int64_t swipt_local_pb_change_count(void);
void swipt_local_pb_read(
    const char *const *text_types,
    size_t text_count,
    const char *const *image_types,
    size_t image_count,
    swipt_local_pb_snapshot *out
);
void swipt_local_pb_snapshot_free(swipt_local_pb_snapshot *snapshot);
int64_t swipt_local_pb_write(const char *const *types, size_t type_count, const void *data, size_t length);
