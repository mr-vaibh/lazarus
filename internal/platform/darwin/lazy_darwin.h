// Lazy loading of CoreFoundation, IOKit and Security.
//
// The lazarus binary is also exec'd as a hook with a < 10 ms budget, so it must not link
// Apple frameworks at load time (dyld costs ~2 ms). Headers are included only for types,
// enums and macros; every function and exported global is resolved with dlsym on first use.
// Never call a framework function directly in this package and never use CFSTR() (it
// references a CoreFoundation symbol): go through lz_cf / lz_iokit / lz_sec.
#ifndef LZ_LAZY_H
#define LZ_LAZY_H

#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/ps/IOPSKeys.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <Security/Security.h>

#define LZ_CF_FUNCS(X) \
	X(CFRelease) X(CFRetain) X(CFGetTypeID) X(CFEqual) \
	X(CFNumberGetTypeID) X(CFNumberGetValue) X(CFBooleanGetValue) \
	X(CFArrayGetTypeID) X(CFArrayGetCount) X(CFArrayGetValueAtIndex) \
	X(CFDictionaryGetTypeID) X(CFDictionaryGetValue) X(CFDictionaryCreateMutable) X(CFDictionarySetValue) \
	X(CFStringGetTypeID) X(CFStringCreateWithCString) X(CFStringGetLength) \
	X(CFStringGetMaximumSizeForEncoding) X(CFStringGetCString) \
	X(CFDataGetTypeID) X(CFDataCreate) X(CFDataGetLength) X(CFDataGetBytePtr) \
	X(CFRunLoopGetCurrent) X(CFRunLoopAddSource) X(CFRunLoopRemoveSource) \
	X(CFRunLoopRunInMode) X(CFRunLoopStop) X(CFRunLoopWakeUp)

#define LZ_CF_VARS(X) \
	X(kCFRunLoopDefaultMode) X(kCFBooleanTrue) \
	X(kCFTypeDictionaryKeyCallBacks) X(kCFTypeDictionaryValueCallBacks)

#define LZ_IOKIT_FUNCS(X) \
	X(IOPSCopyPowerSourcesInfo) X(IOPSCopyPowerSourcesList) X(IOPSGetProvidingPowerSourceType) \
	X(IOPSGetPowerSourceDescription) X(IOPSNotificationCreateRunLoopSource) \
	X(IORegisterForSystemPower) X(IODeregisterForSystemPower) X(IOAllowPowerChange) \
	X(IONotificationPortGetRunLoopSource) X(IONotificationPortDestroy) X(IOServiceClose) \
	X(IOPMFindPowerManagement) X(IOPMSleepSystem)

#define LZ_SEC_FUNCS(X) X(SecItemAdd) X(SecItemUpdate) X(SecItemCopyMatching) X(SecItemDelete)

#define LZ_SEC_VARS(X) \
	X(kSecClass) X(kSecClassGenericPassword) X(kSecAttrService) X(kSecAttrAccount) \
	X(kSecValueData) X(kSecAttrAccessible) X(kSecAttrAccessibleAfterFirstUnlock) \
	X(kSecReturnData) X(kSecReturnAttributes) X(kSecMatchLimit) X(kSecMatchLimitOne) X(kSecMatchLimitAll)

#define LZ_MEMBER(n) __typeof__(n) *n;

typedef struct { LZ_CF_FUNCS(LZ_MEMBER) LZ_CF_VARS(LZ_MEMBER) } lz_cf_t;
typedef struct {
	LZ_IOKIT_FUNCS(LZ_MEMBER)
	// IOPSKeys.h string macros, created once with CFStringCreateWithCString.
	CFStringRef sACPower, sType, sInternalBattery, sIsPresent, sCurrentCapacity, sMaxCapacity, sPowerSourceState;
} lz_iokit_t;
typedef struct { LZ_SEC_FUNCS(LZ_MEMBER) LZ_SEC_VARS(LZ_MEMBER) } lz_sec_t;

extern lz_cf_t lz_cf;
extern lz_iokit_t lz_iokit;
extern lz_sec_t lz_sec;

// Each returns 0 on success; on failure, lz_load_error() describes why. Thread-safe, run once.
int lz_cf_load(void);
int lz_iokit_load(void); // also loads CoreFoundation
int lz_sec_load(void);   // also loads CoreFoundation
const char *lz_load_error(void);

#endif
