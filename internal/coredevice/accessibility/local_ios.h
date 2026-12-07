#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

bool swipt_ax_process_request(
    const void *bytes,
    size_t length,
    double timeout,
    void **out_bytes,
    size_t *out_length,
    char **out_error
);
