package platform

import (
	"context"
	"testing"
	"time"
)

// TestFixedClock: a test can move time without sleeping.
func TestFixedClock(t *testing.T) {
	clock := &FixedClock{Current: time.Unix(1_700_000_000, 0)}

	if clock.Now().Unix() != 1_700_000_000 {
		t.Fatalf("now = %d", clock.Now().Unix())
	}

	clock.Advance(time.Hour)

	if clock.Now().Unix() != 1_700_003_600 {
		t.Fatalf("now = %d", clock.Now().Unix())
	}
}

// TestRealClockIsUsableAsAValue pins that the zero value works, so a caller does not
// have to remember how to construct it.
func TestRealClockIsUsableAsAValue(t *testing.T) {
	var clock RealClock

	if clock.Now().IsZero() {
		t.Fatal("the system clock returned zero")
	}
}

// TestMemoryKVGetReturnsACopy: Put copies on the way in, so Get must copy on the way
// out; otherwise a caller that mutated the returned slice would rewrite the value the
// store holds, and the next reader would see it.
func TestMemoryKVGetReturnsACopy(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryKV()

	if err := store.Put(ctx, "k", []byte("value")); err != nil {
		t.Fatal(err)
	}

	first, found, err := store.Get(ctx, "k")

	if err != nil || !found {
		t.Fatalf("get = %v, %v", found, err)
	}

	first[0] = 'X'

	second, _, _ := store.Get(ctx, "k")

	if string(second) != "value" {
		t.Fatalf("the store was mutated through a returned slice: %q", second)
	}
}
