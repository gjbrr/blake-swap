//go:build !js

package worker

import (
	"testing"

	"github.com/gjbrr/blake-swap/pkg/swap"
)

// countingCloser is the wallet cache's Close, as resetHead sees it.
type countingCloser struct{ closes int }

func (c *countingCloser) Close() error {
	c.closes++

	return nil
}

// TestResetHeadForgetsThePlanAndClosesTheWallet: importing a vault replaces the
// store the head was built from, so the built head must go — and its wallet
// cache must be flushed and stopped exactly once, not left writing to the old
// database behind the imported one.
func TestResetHeadForgetsThePlanAndClosesTheWallet(t *testing.T) {
	closer := &countingCloser{}

	domain := &engineDomain{
		head:       &headPlan{Network: "regtest"},
		headEngine: &swap.Engine{},
		headCloser: closer,
	}

	domain.resetHead()

	if domain.head != nil || domain.headEngine != nil || domain.headDomain != nil {
		t.Fatalf("reset left a head behind: plan=%v engine=%v domain=%v",
			domain.head, domain.headEngine, domain.headDomain)
	}

	if domain.headCloser != nil {
		t.Fatal("reset left the wallet closer assigned")
	}

	if closer.closes != 1 {
		t.Fatalf("the wallet cache was closed %d time(s), want 1", closer.closes)
	}

	domain.resetHead()

	if closer.closes != 1 {
		t.Fatalf("a second reset closed the wallet cache again (%d)", closer.closes)
	}
}

// TestResetHeadWithoutABuiltHeadIsSafe: a vault import in a fresh browser has no
// head to forget.
func TestResetHeadWithoutABuiltHeadIsSafe(t *testing.T) {
	domain := &engineDomain{}

	domain.resetHead()

	if domain.head != nil || domain.headEngine != nil {
		t.Fatal("reset on an empty domain created state")
	}
}
