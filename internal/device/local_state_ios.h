#pragma once

#include <stdint.h>

int32_t swipt_local_lock_state(void);
void *swipt_local_notify_create(void);
uint32_t swipt_local_notify_add(void *observer, uintptr_t handle, const char *name);
void swipt_local_notify_stop(void *observer);
