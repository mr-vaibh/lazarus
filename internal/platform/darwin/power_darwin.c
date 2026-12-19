//go:build darwin

#include <stdlib.h>
#include <stdatomic.h>
#include <IOKit/IOMessage.h>
#include "lazy_darwin.h"
#include "power_darwin.h"
#include "_cgo_export.h"

static int dict_int(CFDictionaryRef d, CFStringRef key, int *out) {
	CFNumberRef n = (CFNumberRef)lz_cf.CFDictionaryGetValue(d, key);
	if (n == NULL || lz_cf.CFGetTypeID(n) != lz_cf.CFNumberGetTypeID()) return 0;
	return lz_cf.CFNumberGetValue(n, kCFNumberIntType, out) ? 1 : 0;
}

int lz_power_status_get(lz_power_status *out) {
	out->has_battery = 0;
	out->on_ac = 1;
	out->percent = -1;
	if (lz_iokit_load() != 0) return -100;
	CFTypeRef blob = lz_iokit.IOPSCopyPowerSourcesInfo();
	if (blob == NULL) return -1;
	CFArrayRef list = lz_iokit.IOPSCopyPowerSourcesList(blob);
	if (list == NULL) { lz_cf.CFRelease(blob); return -2; }

	CFStringRef provider = lz_iokit.IOPSGetProvidingPowerSourceType(blob); // not owned
	if (provider != NULL) {
		out->on_ac = lz_cf.CFEqual(provider, lz_iokit.sACPower) ? 1 : 0;
	}
	CFIndex n = lz_cf.CFArrayGetCount(list);
	for (CFIndex i = 0; i < n; i++) {
		CFDictionaryRef d = lz_iokit.IOPSGetPowerSourceDescription(blob, lz_cf.CFArrayGetValueAtIndex(list, i)); // not owned
		if (d == NULL) continue;
		CFStringRef type = (CFStringRef)lz_cf.CFDictionaryGetValue(d, lz_iokit.sType);
		if (type == NULL || !lz_cf.CFEqual(type, lz_iokit.sInternalBattery)) continue;
		CFBooleanRef present = (CFBooleanRef)lz_cf.CFDictionaryGetValue(d, lz_iokit.sIsPresent);
		if (present != NULL && !lz_cf.CFBooleanGetValue(present)) continue;
		out->has_battery = 1;
		int cur = 0, max = 0;
		if (dict_int(d, lz_iokit.sCurrentCapacity, &cur) && dict_int(d, lz_iokit.sMaxCapacity, &max) && max > 0) {
			int p = (int)((cur * 100 + max / 2) / max);
			if (p < 0) p = 0;
			if (p > 100) p = 100;
			out->percent = p;
		}
		CFStringRef state = (CFStringRef)lz_cf.CFDictionaryGetValue(d, lz_iokit.sPowerSourceState);
		if (state != NULL) {
			out->on_ac = lz_cf.CFEqual(state, lz_iokit.sACPower) ? 1 : 0;
		}
		break;
	}
	lz_cf.CFRelease(list);
	lz_cf.CFRelease(blob);
	return 0;
}

struct lz_power_sub {
	uintptr_t handle;
	CFRunLoopRef rl;
	CFRunLoopSourceRef ps_src;
	io_connect_t root;
	IONotificationPortRef port;
	io_object_t notifier;
	atomic_int stop;
};

static void ps_callback(void *ctx) {
	lz_power_sub *s = (lz_power_sub *)ctx;
	lzPowerEvent(s->handle, LZ_EV_CHANGED);
}

static void sleep_callback(void *refcon, io_service_t service, natural_t msg, void *arg) {
	(void)service;
	lz_power_sub *s = (lz_power_sub *)refcon;
	switch (msg) {
	case kIOMessageCanSystemSleep:
		lz_iokit.IOAllowPowerChange(s->root, (long)arg);
		break;
	case kIOMessageSystemWillSleep:
		lzPowerEvent(s->handle, LZ_EV_WILL_SLEEP); // synchronous, bounded on the Go side
		lz_iokit.IOAllowPowerChange(s->root, (long)arg);
		break;
	case kIOMessageSystemHasPoweredOn:
		lzPowerEvent(s->handle, LZ_EV_DID_WAKE);
		break;
	default:
		break;
	}
}

// lz_power_sub_new must be called on the thread that will call lz_power_sub_run.
lz_power_sub *lz_power_sub_new(uintptr_t handle, int *err) {
	if (lz_iokit_load() != 0) { *err = 100; return NULL; }
	lz_power_sub *s = calloc(1, sizeof(*s));
	if (s == NULL) { *err = 1; return NULL; }
	s->handle = handle;
	atomic_init(&s->stop, 0);
	s->rl = lz_cf.CFRunLoopGetCurrent();
	lz_cf.CFRetain(s->rl);

	s->ps_src = lz_iokit.IOPSNotificationCreateRunLoopSource(ps_callback, s);
	if (s->ps_src == NULL) { *err = 2; lz_power_sub_free(s); return NULL; }
	lz_cf.CFRunLoopAddSource(s->rl, s->ps_src, *lz_cf.kCFRunLoopDefaultMode);

	s->root = lz_iokit.IORegisterForSystemPower(s, &s->port, sleep_callback, &s->notifier);
	if (s->root == MACH_PORT_NULL) { *err = 3; lz_power_sub_free(s); return NULL; }
	lz_cf.CFRunLoopAddSource(s->rl, lz_iokit.IONotificationPortGetRunLoopSource(s->port), *lz_cf.kCFRunLoopDefaultMode);
	*err = 0;
	return s;
}

void lz_power_sub_run(lz_power_sub *s) {
	while (!atomic_load(&s->stop)) {
		SInt32 r = lz_cf.CFRunLoopRunInMode(*lz_cf.kCFRunLoopDefaultMode, 1.0e10, false);
		if (r == kCFRunLoopRunFinished) break; // no sources: nothing to wait for
	}
}

// lz_power_sub_stop may be called from any thread.
void lz_power_sub_stop(lz_power_sub *s) {
	atomic_store(&s->stop, 1);
	lz_cf.CFRunLoopStop(s->rl);
	lz_cf.CFRunLoopWakeUp(s->rl);
}

// lz_power_sub_free must be called after lz_power_sub_run returned.
void lz_power_sub_free(lz_power_sub *s) {
	if (s == NULL) return;
	if (s->ps_src != NULL) {
		lz_cf.CFRunLoopRemoveSource(s->rl, s->ps_src, *lz_cf.kCFRunLoopDefaultMode);
		lz_cf.CFRelease(s->ps_src);
	}
	if (s->root != MACH_PORT_NULL) {
		lz_cf.CFRunLoopRemoveSource(s->rl, lz_iokit.IONotificationPortGetRunLoopSource(s->port), *lz_cf.kCFRunLoopDefaultMode);
		lz_iokit.IODeregisterForSystemPower(&s->notifier);
		lz_iokit.IOServiceClose(s->root);
		lz_iokit.IONotificationPortDestroy(s->port);
	}
	if (s->rl != NULL) lz_cf.CFRelease(s->rl);
	free(s);
}

int lz_sleep_now(void) {
	if (lz_iokit_load() != 0) return -100;
	io_connect_t fb = lz_iokit.IOPMFindPowerManagement(MACH_PORT_NULL);
	if (fb == MACH_PORT_NULL) return -1;
	IOReturn r = lz_iokit.IOPMSleepSystem(fb);
	lz_iokit.IOServiceClose(fb);
	return r == kIOReturnSuccess ? 0 : (int)r;
}
