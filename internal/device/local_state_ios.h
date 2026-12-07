#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

int32_t swipt_local_lock_state(void);
void *swipt_local_notify_start(uintptr_t handle, const char *const *names, size_t count, char **out_error);
void swipt_local_notify_stop(void *observer);
