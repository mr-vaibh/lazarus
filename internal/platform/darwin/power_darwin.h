// Helpers for power.go (IOKit power sources and system sleep notifications).
#ifndef LZ_POWER_H
#define LZ_POWER_H

#include <stdint.h>

typedef struct {
	int has_battery;
	int on_ac;
	int percent; // -1 unknown
} lz_power_status;

// Kinds passed to the Go callback lzPowerEvent.
enum { LZ_EV_CHANGED = 1, LZ_EV_WILL_SLEEP = 2, LZ_EV_DID_WAKE = 3 };

typedef struct lz_power_sub lz_power_sub;

int lz_power_status_get(lz_power_status *out);
lz_power_sub *lz_power_sub_new(uintptr_t handle, int *err);
void lz_power_sub_run(lz_power_sub *s);
void lz_power_sub_stop(lz_power_sub *s);
void lz_power_sub_free(lz_power_sub *s);
int lz_sleep_now(void);
const char *lz_load_error(void); // see lazy_darwin.h

#endif
