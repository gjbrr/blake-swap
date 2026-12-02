package marketflow

import (
	"github.com/gjbrr/blake-swap/pkg/market"
)

// DealOutcome is what a maker's own record says about the deal a listing became.
//
// The market lane cannot read it from a relay. A swap's settlement facts are signed
// messages addressed to the counterparty and a durable state machine on each machine,
// and the local record is the authority for how it ended. This is the one input a
// status sweep needs from outside the market, and it is why the sweep runs on the
// maker's client rather than on a server.
type DealOutcome string

// The three things a maker's record can say.
const (
	// DealLive is no record, or a deal that has not finished. It is the zero value on
	// purpose: a listing whose deal this client knows nothing about must not be
	// described as anything, and silence is the honest description.
	DealLive DealOutcome = ""
	// DealSettled is a swap that reached COMPLETE.
	DealSettled DealOutcome = "settled"
	// DealFailed is a swap that ended without a settlement, in a refund.
	DealFailed DealOutcome = "failed"
)

// NextStatus is the status a listing should carry now, and whether that is a change.
//
// Two inputs, because two things move a listing that has already been signed. A pending
// listing moves on evidence the book already derived: a take was accepted, the maker
// cancelled, or the deadline passed while nobody was looking. That is why the derived
// state is an argument rather than a clock check here: the clock has already been
// applied, once, in DeriveState.
//
// An in-progress listing moves on its deal: success when the deal settled, canceled when
// it ended without one. Nothing moves a terminal listing, and nothing expires an
// in-progress one, because its own deadline was the deadline for taking it and the deal
// it became carries later timeouts of its own.
func NextStatus(
	tagged market.Status, derived OfferState, outcome DealOutcome,
) (market.Status, bool) {
	switch tagged {
	case market.StatusPending:
		if derived != tagged && market.CanTransition(tagged, derived) {
			return derived, true
		}

	case market.StatusInProgress:
		switch outcome {
		case DealSettled:
			return market.StatusSuccess, true
		case DealFailed:
			return market.StatusCanceled, true
		}
	}

	return tagged, false
}
