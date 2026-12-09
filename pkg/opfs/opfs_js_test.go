//go:build js && wasm

package opfs

import "testing"

// TestStorageRefusalsAreErrors: the browser mirror is optional, and a runtime
// without OPFS must be told so rather than panicking inside a file operation.
// Node has no navigator.storage, which is the case this runs in.
func TestStorageRefusalsAreErrors(t *testing.T) {
	if Supported() {
		t.Skip("this runtime has OPFS; the refusal paths cannot be reached")
	}

	if err := Write("mirror", []byte("chain")); err == nil {
		t.Fatal("a write without storage was accepted")
	}

	if _, err := Read("mirror"); err == nil {
		t.Fatal("a read without storage was accepted")
	}

	if err := Remove("mirror"); err == nil {
		t.Fatal("a removal without storage was accepted")
	}
}
