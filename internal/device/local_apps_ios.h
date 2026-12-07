#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef enum {
    SWIPT_LOCAL_APPS_OK,
    SWIPT_LOCAL_APPS_FAILED,
    SWIPT_LOCAL_APPS_INVALID,
    SWIPT_LOCAL_APPS_UNTRUSTED,
} swipt_local_apps_status;

typedef enum {
    SWIPT_LOCAL_PROCESS_EXITED,
    SWIPT_LOCAL_PROCESS_RUNNING,
    SWIPT_LOCAL_PROCESS_SUSPENDED,
    SWIPT_LOCAL_PROCESS_FOREGROUND,
} swipt_local_process_state;

typedef struct {
    char *bundle_id;
    char *name;
    char *path;
    char *version;
    char *bundle_version;
} swipt_local_app;

typedef struct {
    int32_t pid;
    char *bundle_id;
    swipt_local_process_state state;
} swipt_local_process;

void swipt_local_list_apps(swipt_local_app **out, size_t *count);
void swipt_local_apps_free(swipt_local_app *list, size_t count);
void *swipt_local_app_icon(const char *bundle_id, size_t *out_len);
void swipt_local_launch_app(const char *bundle_id, const char *payload_url, bool restart, bool animated, uintptr_t handle);
swipt_local_apps_status swipt_local_process_snapshot(int32_t pid, swipt_local_process **out, size_t *count, char **out_error);
void swipt_local_process_snapshot_free(swipt_local_process *list, size_t count);
void *swipt_local_process_watch_start(uintptr_t handle);
void swipt_local_process_watch_stop(void *watch);
