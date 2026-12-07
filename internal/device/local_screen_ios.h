#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

bool swipt_local_screenshot(uint32_t display_id, int32_t width, int32_t height, int32_t turns, void **out_png, size_t *out_length, char **out_error);

void *swipt_local_display_watch(uintptr_t handle, uint32_t display_id, char **out_error);
void swipt_local_display_unwatch(void *watch);

void *swipt_local_screen_start(uintptr_t handle, uint32_t display_id, int32_t width, int32_t height, int32_t turns, int32_t fps, char **out_error);
void swipt_local_screen_set_frames(void *capture, bool enabled);
void swipt_local_screen_set_encoding(void *capture, bool enabled, int32_t width, int32_t height, uint64_t bitrate);
void swipt_local_screen_set_turns(void *capture, int32_t turns);
void swipt_local_screen_request_keyframe(void *capture);
void swipt_local_screen_stop(void *capture);

void swipt_local_screen_retain(void *buffer);
