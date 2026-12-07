#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef enum {
    SWIPT_LOCAL_APPS_OK,
    SWIPT_LOCAL_APPS_FAILED,
    SWIPT_LOCAL_APPS_INVALID,
    SWIPT_LOCAL_APPS_NOT_FOUND,
    SWIPT_LOCAL_APPS_UNTRUSTED,
    SWIPT_LOCAL_APPS_TIMEOUT,
} swipt_local_apps_status;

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
    uint8_t task_state;
    bool visible;
} swipt_local_rbs_process;

swipt_local_apps_status swipt_local_list_apps(swipt_local_app **out, size_t *count, char **out_error);
void swipt_local_apps_free(swipt_local_app *list, size_t count);
swipt_local_apps_status swipt_local_app_icon(const char *bundle_id, void **out_png, size_t *out_len, char **out_error);
swipt_local_apps_status swipt_local_launch_app(
    const char *bundle_id,
    const char *payload_url,
    bool restart,
    bool animated,
    double timeout,
    char **out_error
);
swipt_local_apps_status swipt_local_rbs_snapshot(int32_t pid, swipt_local_rbs_process **out, size_t *count, char **out_error);
void swipt_local_rbs_snapshot_free(swipt_local_rbs_process *list, size_t count);
void *swipt_local_rbs_watch_start(uintptr_t handle, char **out_error);
void swipt_local_rbs_watch_stop(void *monitor);
