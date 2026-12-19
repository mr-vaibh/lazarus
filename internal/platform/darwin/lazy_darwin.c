//go:build darwin

#include <dlfcn.h>
#include <pthread.h>
#include <stdio.h>
#include "lazy_darwin.h"

lz_cf_t lz_cf;
lz_iokit_t lz_iokit;
lz_sec_t lz_sec;

static char lz_err[512];
static int cf_rc = -1, iokit_rc = -1, sec_rc = -1;
static pthread_once_t cf_once = PTHREAD_ONCE_INIT, iokit_once = PTHREAD_ONCE_INIT, sec_once = PTHREAD_ONCE_INIT;

static void set_err(const char *what, const char *name) {
	const char *e = dlerror();
	snprintf(lz_err, sizeof lz_err, "%s %s: %s", what, name, e ? e : "unknown error");
}

static void *open_fw(const char *path) {
	void *h = dlopen(path, RTLD_LAZY | RTLD_LOCAL);
	if (h == NULL) set_err("dlopen", path);
	return h;
}

#define LZ_RESOLVE(n) \
	if ((*(void **)&tbl->n = dlsym(h, #n)) == NULL) { set_err("dlsym", #n); return -1; }

static int resolve_cf(void *h) {
	lz_cf_t *tbl = &lz_cf;
	LZ_CF_FUNCS(LZ_RESOLVE)
	LZ_CF_VARS(LZ_RESOLVE)
	return 0;
}

static int resolve_iokit(void *h) {
	lz_iokit_t *tbl = &lz_iokit;
	LZ_IOKIT_FUNCS(LZ_RESOLVE)
	return 0;
}

static int resolve_sec(void *h) {
	lz_sec_t *tbl = &lz_sec;
	LZ_SEC_FUNCS(LZ_RESOLVE)
	LZ_SEC_VARS(LZ_RESOLVE)
	return 0;
}

static void cf_init(void) {
	void *h = open_fw("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation");
	cf_rc = (h != NULL && resolve_cf(h) == 0) ? 0 : -1;
}

static CFStringRef mkstr(const char *s) {
	return lz_cf.CFStringCreateWithCString(NULL, s, kCFStringEncodingUTF8); // never released
}

static void iokit_init(void) {
	void *h = open_fw("/System/Library/Frameworks/IOKit.framework/IOKit");
	if (h == NULL || resolve_iokit(h) != 0) return;
	lz_iokit.sACPower = mkstr(kIOPSACPowerValue);
	lz_iokit.sType = mkstr(kIOPSTypeKey);
	lz_iokit.sInternalBattery = mkstr(kIOPSInternalBatteryType);
	lz_iokit.sIsPresent = mkstr(kIOPSIsPresentKey);
	lz_iokit.sCurrentCapacity = mkstr(kIOPSCurrentCapacityKey);
	lz_iokit.sMaxCapacity = mkstr(kIOPSMaxCapacityKey);
	lz_iokit.sPowerSourceState = mkstr(kIOPSPowerSourceStateKey);
	if (!lz_iokit.sACPower || !lz_iokit.sType || !lz_iokit.sInternalBattery || !lz_iokit.sIsPresent ||
	    !lz_iokit.sCurrentCapacity || !lz_iokit.sMaxCapacity || !lz_iokit.sPowerSourceState) {
		snprintf(lz_err, sizeof lz_err, "CFStringCreateWithCString failed");
		return;
	}
	iokit_rc = 0;
}

static void sec_init(void) {
	void *h = open_fw("/System/Library/Frameworks/Security.framework/Security");
	sec_rc = (h != NULL && resolve_sec(h) == 0) ? 0 : -1;
}

int lz_cf_load(void) {
	pthread_once(&cf_once, cf_init);
	return cf_rc;
}

int lz_iokit_load(void) {
	if (lz_cf_load() != 0) return -1;
	pthread_once(&iokit_once, iokit_init);
	return iokit_rc;
}

int lz_sec_load(void) {
	if (lz_cf_load() != 0) return -1;
	pthread_once(&sec_once, sec_init);
	return sec_rc;
}

const char *lz_load_error(void) { return lz_err; }
