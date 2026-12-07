#pragma once

#include <stddef.h>
#include <stdint.h>

typedef struct {
    int32_t pid;
    char *executable;
} swipt_local_process;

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

int32_t swipt_local_list_processes(swipt_local_process **out, size_t *count);
void swipt_local_processes_free(swipt_local_process *list, size_t count);

void *swipt_local_sysmon_start(
    uintptr_t handle,
    uint64_t interval_ms,
    const char *const *process_attributes,
    size_t process_count,
    const char *const *system_attributes,
    size_t system_count,
    char **out_error
);
void swipt_local_sysmon_stop(void *tap);
