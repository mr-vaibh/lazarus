//go:build darwin

package darwin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"sort"
	"testing"
)

func testKeychain(t *testing.T) Keychain {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	k := Keychain{Service: "lazarus-test-" + hex.EncodeToString(b)}
	t.Cleanup(func() {
		keys, err := k.List("")
		if err != nil {
			t.Errorf("cleanup list: %v", err)
		}
		for _, key := range keys {
			if err := k.Delete(key); err != nil {
				t.Errorf("cleanup delete %s: %v", key, err)
			}
		}
		if left, _ := k.List(""); len(left) != 0 {
			t.Errorf("items left in %s: %v", k.Service, left)
		}
	})
	return k
}

func TestKeychainRoundTrip(t *testing.T) {
	k := testKeychain(t)
	if _, err := k.Get("lazarus/p1/MISSING"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing get: want ErrNotExist, got %v", err)
	}
	if err := k.Put("lazarus/p1/TOKEN", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := k.Put("lazarus/p1/TOKEN", "v2 ünïcode"); err != nil { // update path
		t.Fatal(err)
	}
	if err := k.Put("lazarus/p2/EMPTY", ""); err != nil {
		t.Fatal(err)
	}
	if err := k.Put("other/x", "y"); err != nil {
		t.Fatal(err)
	}
	if v, err := k.Get("lazarus/p1/TOKEN"); err != nil || v != "v2 ünïcode" {
		t.Fatalf("get = %q, %v", v, err)
	}
	if v, err := k.Get("lazarus/p2/EMPTY"); err != nil || v != "" {
		t.Fatalf("get empty = %q, %v", v, err)
	}
	keys, err := k.List("lazarus/")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	if len(keys) != 2 || keys[0] != "lazarus/p1/TOKEN" || keys[1] != "lazarus/p2/EMPTY" {
		t.Fatalf("list = %v", keys)
	}
	if err := k.Delete("lazarus/p1/TOKEN"); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete("lazarus/p1/TOKEN"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := k.Get("lazarus/p1/TOKEN"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestKeychainListEmpty(t *testing.T) {
	k := testKeychain(t)
	keys, err := k.List("")
	if err != nil || len(keys) != 0 {
		t.Fatalf("list on empty service = %v, %v", keys, err)
	}
}
