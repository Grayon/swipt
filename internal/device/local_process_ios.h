#pragma once

#include <stddef.h>
#include <stdint.h>
#include <sys/param.h>

int proc_pidpath(int pid, void *buffer, uint32_t buffer_size);

enum {
    SWIPT_SYSMON_NULL,
    SWIPT_SYSMON_INT64,
    SWIPT_SYSMON_UINT64,
    SWIPT_SYSMON_DOUBLE,
    SWIPT_SYSMON_BOOL,
    SWIPT_SYSMON_STRING,
};

enum {
    SWIPT_SYSMON_PROCESSES,
    SWIPT_SYSMON_SYSTEM,
};

typedef struct {
    uint8_t kind;
    uint64_t bits;
    const char *string;
} swipt_sysmon_value;

void *swipt_local_sysmon_start(
    uintptr_t handle,
    uint64_t interval_ms,
    const char *const *process_attributes,
    size_t process_count,
    const char *const *system_attributes,
    size_t system_count
);
void swipt_local_sysmon_stop(void *tap);
