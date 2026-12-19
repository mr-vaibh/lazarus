//go:build darwin

package darwin

/*
#include <stdlib.h>
#include <string.h>
#include "lazy_darwin.h"

// LZ_ERR_LOAD is returned when Security.framework could not be loaded.
#define LZ_ERR_LOAD (-1000001)

static CFStringRef lz_str(const char *s) {
	return lz_cf.CFStringCreateWithCString(NULL, s, kCFStringEncodingUTF8);
}

// lz_kc_query returns a new mutable generic-password query for service (and account if non-NULL).
static CFMutableDictionaryRef lz_kc_query(const char *service, const char *account) {
	CFMutableDictionaryRef q = lz_cf.CFDictionaryCreateMutable(NULL, 0,
		lz_cf.kCFTypeDictionaryKeyCallBacks, lz_cf.kCFTypeDictionaryValueCallBacks);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecClass, *lz_sec.kSecClassGenericPassword);
	CFStringRef s = lz_str(service);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecAttrService, s);
	lz_cf.CFRelease(s);
	if (account != NULL) {
		CFStringRef a = lz_str(account);
		lz_cf.CFDictionarySetValue(q, *lz_sec.kSecAttrAccount, a);
		lz_cf.CFRelease(a);
	}
	return q;
}

static OSStatus lz_kc_put(const char *service, const char *account, const void *val, int n) {
	if (lz_sec_load() != 0) return LZ_ERR_LOAD;
	CFDataRef data = lz_cf.CFDataCreate(NULL, (const UInt8 *)val, n);
	CFMutableDictionaryRef q = lz_kc_query(service, account);
	CFMutableDictionaryRef upd = lz_cf.CFDictionaryCreateMutable(NULL, 0,
		lz_cf.kCFTypeDictionaryKeyCallBacks, lz_cf.kCFTypeDictionaryValueCallBacks);
	lz_cf.CFDictionarySetValue(upd, *lz_sec.kSecValueData, data);
	OSStatus st = lz_sec.SecItemUpdate(q, upd);
	if (st == errSecItemNotFound) {
		lz_cf.CFDictionarySetValue(q, *lz_sec.kSecValueData, data);
		lz_cf.CFDictionarySetValue(q, *lz_sec.kSecAttrAccessible, *lz_sec.kSecAttrAccessibleAfterFirstUnlock);
		st = lz_sec.SecItemAdd(q, NULL);
	}
	lz_cf.CFRelease(upd);
	lz_cf.CFRelease(q);
	lz_cf.CFRelease(data);
	return st;
}

// lz_kc_get returns the value in *out (malloc'd, caller frees).
static OSStatus lz_kc_get(const char *service, const char *account, void **out, int *n) {
	if (lz_sec_load() != 0) return LZ_ERR_LOAD;
	*out = NULL;
	*n = 0;
	CFMutableDictionaryRef q = lz_kc_query(service, account);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecReturnData, *lz_cf.kCFBooleanTrue);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecMatchLimit, *lz_sec.kSecMatchLimitOne);
	CFTypeRef res = NULL;
	OSStatus st = lz_sec.SecItemCopyMatching(q, &res);
	lz_cf.CFRelease(q);
	if (st != errSecSuccess) return st;
	if (res == NULL || lz_cf.CFGetTypeID(res) != lz_cf.CFDataGetTypeID()) {
		if (res != NULL) lz_cf.CFRelease(res);
		return errSecDecode;
	}
	CFIndex len = lz_cf.CFDataGetLength((CFDataRef)res);
	*out = malloc(len > 0 ? len : 1);
	if (*out == NULL) { lz_cf.CFRelease(res); return errSecAllocate; }
	memcpy(*out, lz_cf.CFDataGetBytePtr((CFDataRef)res), len);
	*n = (int)len;
	lz_cf.CFRelease(res);
	return errSecSuccess;
}

static OSStatus lz_kc_delete(const char *service, const char *account) {
	if (lz_sec_load() != 0) return LZ_ERR_LOAD;
	CFMutableDictionaryRef q = lz_kc_query(service, account);
	OSStatus st = lz_sec.SecItemDelete(q);
	lz_cf.CFRelease(q);
	return st;
}

// lz_kc_list returns NUL-terminated account names concatenated in *out (malloc'd).
static OSStatus lz_kc_list(const char *service, char **out, int *n) {
	if (lz_sec_load() != 0) return LZ_ERR_LOAD;
	*out = NULL;
	*n = 0;
	CFMutableDictionaryRef q = lz_kc_query(service, NULL);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecReturnAttributes, *lz_cf.kCFBooleanTrue);
	lz_cf.CFDictionarySetValue(q, *lz_sec.kSecMatchLimit, *lz_sec.kSecMatchLimitAll);
	CFTypeRef res = NULL;
	OSStatus st = lz_sec.SecItemCopyMatching(q, &res);
	lz_cf.CFRelease(q);
	if (st != errSecSuccess) return st;
	if (res == NULL || lz_cf.CFGetTypeID(res) != lz_cf.CFArrayGetTypeID()) {
		if (res != NULL) lz_cf.CFRelease(res);
		return errSecDecode;
	}
	CFArrayRef arr = (CFArrayRef)res;
	CFIndex count = lz_cf.CFArrayGetCount(arr);
	size_t cap = 256, used = 0;
	char *buf = malloc(cap);
	if (buf == NULL) { lz_cf.CFRelease(res); return errSecAllocate; }
	for (CFIndex i = 0; i < count; i++) {
		CFDictionaryRef d = lz_cf.CFArrayGetValueAtIndex(arr, i);
		if (d == NULL || lz_cf.CFGetTypeID(d) != lz_cf.CFDictionaryGetTypeID()) continue;
		CFStringRef acct = lz_cf.CFDictionaryGetValue(d, *lz_sec.kSecAttrAccount);
		if (acct == NULL || lz_cf.CFGetTypeID(acct) != lz_cf.CFStringGetTypeID()) continue;
		CFIndex max = lz_cf.CFStringGetMaximumSizeForEncoding(lz_cf.CFStringGetLength(acct), kCFStringEncodingUTF8) + 1;
		while (used + (size_t)max > cap) {
			cap *= 2;
			char *nb = realloc(buf, cap);
			if (nb == NULL) { free(buf); lz_cf.CFRelease(res); return errSecAllocate; }
			buf = nb;
		}
		if (!lz_cf.CFStringGetCString(acct, buf + used, max, kCFStringEncodingUTF8)) continue;
		used += strlen(buf + used) + 1;
	}
	lz_cf.CFRelease(res);
	*out = buf;
	*n = (int)used;
	return errSecSuccess;
}
*/
import "C"

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"
)

// DefaultKeychainService is the Keychain service name used when Keychain.Service is empty.
const DefaultKeychainService = "lazarus"

// Keychain stores secrets as generic passwords in the user's login Keychain.
// The account of each item is the key; values are never logged.
type Keychain struct {
	// Service is the Keychain service attribute; default DefaultKeychainService.
	Service string
}

// KeychainError is a Security framework OSStatus failure.
type KeychainError struct {
	Op     string
	Status int
}

// Error implements error.
func (e *KeychainError) Error() string {
	if e.Status == int(C.LZ_ERR_LOAD) {
		return fmt.Sprintf("keychain %s: load Security.framework: %s", e.Op, C.GoString(C.lz_load_error()))
	}
	return fmt.Sprintf("keychain %s: OSStatus %d", e.Op, e.Status)
}

// Is makes errSecItemNotFound match os.ErrNotExist.
func (e *KeychainError) Is(target error) bool {
	return target == os.ErrNotExist && e.Status == int(C.errSecItemNotFound)
}

func (k Keychain) service() string {
	if k.Service == "" {
		return DefaultKeychainService
	}
	return k.Service
}

func kcCString(s string) (*C.char, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return nil, errors.New("keychain: string contains NUL")
	}
	return C.CString(s), nil
}

func (k Keychain) cargs(key string) (*C.char, *C.char, error) {
	svc, err := kcCString(k.service())
	if err != nil {
		return nil, nil, err
	}
	acct, err := kcCString(key)
	if err != nil {
		C.free(unsafe.Pointer(svc))
		return nil, nil, err
	}
	return svc, acct, nil
}

// Put stores val under key, replacing any existing value.
func (k Keychain) Put(key, val string) error {
	svc, acct, err := k.cargs(key)
	if err != nil {
		return err
	}
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	b := []byte(val)
	var p unsafe.Pointer
	if len(b) > 0 {
		p = C.CBytes(b)
		defer C.free(p)
	}
	if st := C.lz_kc_put(svc, acct, p, C.int(len(b))); st != C.errSecSuccess {
		return fmt.Errorf("put %q: %w", key, &KeychainError{Op: "put", Status: int(st)})
	}
	return nil
}

// Get returns the value stored under key. A missing key returns an error matching os.ErrNotExist.
func (k Keychain) Get(key string) (string, error) {
	svc, acct, err := k.cargs(key)
	if err != nil {
		return "", err
	}
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	var out unsafe.Pointer
	var n C.int
	if st := C.lz_kc_get(svc, acct, &out, &n); st != C.errSecSuccess {
		return "", fmt.Errorf("get %q: %w", key, &KeychainError{Op: "get", Status: int(st)})
	}
	defer C.free(out)
	return string(C.GoBytes(out, n)), nil
}

// Delete removes key. Deleting a missing key is not an error.
func (k Keychain) Delete(key string) error {
	svc, acct, err := k.cargs(key)
	if err != nil {
		return err
	}
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	st := C.lz_kc_delete(svc, acct)
	if st != C.errSecSuccess && st != C.errSecItemNotFound {
		return fmt.Errorf("delete %q: %w", key, &KeychainError{Op: "delete", Status: int(st)})
	}
	return nil
}

// List returns the keys (accounts) in the service that start with prefix.
func (k Keychain) List(prefix string) ([]string, error) {
	svc, err := kcCString(k.service())
	if err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(svc))
	var out *C.char
	var n C.int
	st := C.lz_kc_list(svc, &out, &n)
	if st == C.errSecItemNotFound {
		return nil, nil
	}
	if st != C.errSecSuccess {
		return nil, fmt.Errorf("list: %w", &KeychainError{Op: "list", Status: int(st)})
	}
	defer C.free(unsafe.Pointer(out))
	var keys []string
	for _, b := range bytes.Split(C.GoBytes(unsafe.Pointer(out), n), []byte{0}) {
		if len(b) == 0 {
			continue
		}
		if s := string(b); strings.HasPrefix(s, prefix) {
			keys = append(keys, s)
		}
	}
	return keys, nil
}
