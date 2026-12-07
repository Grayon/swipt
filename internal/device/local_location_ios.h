#pragma once

void *swipt_local_location_create(void);
void swipt_local_location_set(void *manager, double latitude, double longitude);
void swipt_local_location_destroy(void *manager);
