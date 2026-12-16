package swap

import (
	"context"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/chain"
	"github.com/gjbrr/blake-swap/pkg/contract"
	"github.com/gjbrr/blake-swap/pkg/htlc"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/observe"
	"github.com/gjbrr/blake-swap/pkg/settle"
	"github.com/gjbrr/blake-swap/pkg/state"
)

// ClaimBTC spends Bitcoin's hashlock branch, which is what reveals the secret.
//
// Alice can only do this in BTC_FUNDED, and only with the secret she created. The
// claim is the protocol's pivot: once it is confirmed, Bob can read the preimage
// off the chain and claim BLAKE, which is why the durable state moves through
// SECRET_REVEALED before BTC_CLAIMED.
func (e *Engine) ClaimBTC(ctx context.Context, swapID string) (*SettlementResult, error) {
	swap, err := e.load(ctx, swapID)

	if err != nil {
		return nil, err
	}

	if _, err := e.requireRole(swap, "alice", "BTC claim"); err != nil {
		return nil, err
	}

	if swap.State != state.BTCFunded {
		return nil, fmt.Errorf("claim-btc requires state BTC_FUNDED")
	}

	public, err := e.claimIsPublic(ctx, swap, chain.BTC, e.BTC, htlc.Claim)

	if err != nil {
		return nil, err
	}

	// A claim that is already on the network is recovery, not a new reveal: the
	// preimage is public and the only useful move is to get that claim mined. Only
	// a claim that would publish the secret for the first time is raced against
	// the refund. A recorded txid alone is not evidence of that: the candidate is
	// saved before the broadcast and kept when the broadcast fails.
	if !public {
		if err := e.requireClaimMargin(ctx, chain.BTC, e.BTC, swap.BTCTimeout); err != nil {
			return nil, err
		}
	}

	recovered, err := e.requireRecoveredBranch(ctx, swap, chain.BTC, htlc.Claim)

	if err != nil {
		return nil, err
	}

	if recovered != nil {
		return e.finishRecovered(ctx, swap, chain.BTC, htlc.Claim, recovered, func(swap *model.Swap) error {
			if err := swap.Transition(state.SecretRevealed); err != nil {
				return err
			}

			return swap.Transition(state.BTCClaimed)
		})
	}

	if swap.SecretHex == nil || *swap.SecretHex == "" {
		return nil, fmt.Errorf("this swap has no secret to claim with")
	}

	if err := e.beforeSettlement(ctx, swap, chain.BTC, htlc.Claim); err != nil {
		return nil, err
	}

	if err := contract.VerifyFunding(ctx, e.BTC, swap, chain.BTC); err != nil {
		return nil, err
	}

	derived, err := contract.Derive(ctx, e.BTC, swap, chain.BTC)

	if err != nil {
		return nil, err
	}

	return e.settleAndRecord(ctx, swap, chain.BTC, htlc.Claim, func(destination string) (*settle.Plan, error) {
		return settle.Claim(ctx, e.BTC, settle.Request{
			Chain:       chain.BTC,
			Funding:     chain.Outpoint{TxID: *swap.BTCFundingTxID, Vout: int64(*swap.BTCFundingVout)},
			Destination: destination,
			Descriptor:  derived.Descriptor,
			InputSats:   swap.BTCSats,
			SecretHash:  swap.SecretHash,
			Preimage:    *swap.SecretHex,
			Wallet:      e.BTCWallet,
		}, e.settlementOptions())
	}, func(swap *model.Swap) error {
		if err := swap.Transition(state.SecretRevealed); err != nil {
			return err
		}

		return swap.Transition(state.BTCClaimed)
	})
}

// ClaimBlake spends BLAKE's hashlock branch with the secret Bob read off
// Bitcoin.
//
// The preimage is the *revealed* one, never a local copy: Bob's record gains it
// only from Alice's confirmed Bitcoin claim, and using anything else would claim
// with a secret the chain does not already hold.
func (e *Engine) ClaimBlake(ctx context.Context, swapID string) (*SettlementResult, error) {
	swap, err := e.load(ctx, swapID)

	if err != nil {
		return nil, err
	}

	if _, err := e.requireRole(swap, "bob", "BLAKE claim"); err != nil {
		return nil, err
	}

	if swap.State != state.BTCClaimed {
		return nil, fmt.Errorf("claim-blake requires state BTC_CLAIMED")
	}

	public, err := e.claimIsPublic(ctx, swap, chain.Blake, e.Blake, htlc.Claim)

	if err != nil {
		return nil, err
	}

	if !public {
		if err := e.requireClaimMargin(ctx, chain.Blake, e.Blake, swap.BlakeTimeout); err != nil {
			return nil, err
		}
	}

	recovered, err := e.requireRecoveredBranch(ctx, swap, chain.Blake, htlc.Claim)

	if err != nil {
		return nil, err
	}

	if recovered != nil {
		return e.finishRecovered(ctx, swap, chain.Blake, htlc.Claim, recovered, func(swap *model.Swap) error {
			return swap.Transition(state.BlakeClaimed)
		})
	}

	if swap.RevealedSecretHex == nil || *swap.RevealedSecretHex == "" {
		return nil, fmt.Errorf(
			"this swap has no revealed secret; claim-blake requires the preimage " +
				"from Bitcoin",
		)
	}

	if err := e.beforeSettlement(ctx, swap, chain.Blake, htlc.Claim); err != nil {
		return nil, err
	}

	if err := contract.VerifyFunding(ctx, e.Blake, swap, chain.Blake); err != nil {
		return nil, err
	}

	derived, err := contract.Derive(ctx, e.Blake, swap, chain.Blake)

	if err != nil {
		return nil, err
	}

	return e.settleAndRecord(ctx, swap, chain.Blake, htlc.Claim, func(destination string) (*settle.Plan, error) {
		return settle.Claim(ctx, e.Blake, settle.Request{
			Chain:       chain.Blake,
			Funding:     chain.Outpoint{TxID: *swap.BlakeFundingTxID, Vout: int64(*swap.BlakeFundingVout)},
			Destination: destination,
			Descriptor:  derived.Descriptor,
			InputSats:   swap.BlakeAmountBaseUnits,
			SecretHash:  swap.SecretHash,
			Preimage:    *swap.RevealedSecretHex,
			Wallet:      e.BlakeWallet,
		}, e.settlementOptions())
	}, func(swap *model.Swap) error {
		return swap.Transition(state.BlakeClaimed)
	})
}

// RefundBTC spends Bitcoin's timelock branch: Bob's fallback when Alice never
// claims.
func (e *Engine) RefundBTC(ctx context.Context, swapID string) (*SettlementResult, error) {
	swap, err := e.load(ctx, swapID)

	if err != nil {
		return nil, err
	}

	if _, err := e.requireRole(swap, "bob", "BTC refund"); err != nil {
		return nil, err
	}

	if swap.State != state.BTCFunded {
		return nil, fmt.Errorf("refund-btc requires state BTC_FUNDED")
	}

	recovered, err := e.requireRecoveredBranch(ctx, swap, chain.BTC, htlc.Refund)

	if err != nil {
		return nil, err
	}

	if recovered != nil {
		return e.finishRecovered(ctx, swap, chain.BTC, htlc.Refund, recovered, func(swap *model.Swap) error {
			return swap.Transition(state.BTCRefunded)
		})
	}

	if err := e.beforeSettlement(ctx, swap, chain.BTC, htlc.Refund); err != nil {
		return nil, err
	}

	if err := contract.VerifyFunding(ctx, e.BTC, swap, chain.BTC); err != nil {
		return nil, err
	}

	derived, err := contract.Derive(ctx, e.BTC, swap, chain.BTC)

	if err != nil {
		return nil, err
	}

	return e.settleAndRecord(ctx, swap, chain.BTC, htlc.Refund, func(destination string) (*settle.Plan, error) {
		return settle.Refund(ctx, e.BTC, settle.Request{
			Chain:       chain.BTC,
			Funding:     chain.Outpoint{TxID: *swap.BTCFundingTxID, Vout: int64(*swap.BTCFundingVout)},
			Destination: destination,
			Descriptor:  derived.Descriptor,
			InputSats:   swap.BTCSats,
			Wallet:      e.BTCWallet,
			LockTime:    swap.BTCTimeout,
		}, e.settlementOptions())
	}, func(swap *model.Swap) error {
		return swap.Transition(state.BTCRefunded)
	})
}

// RefundBlake spends BLAKE's timelock branch after the Bitcoin side was refunded.
//
// The BTC_REFUNDED state is re-proved against the active chain first. Stale local
// state is not authority to move money: a reorg can put the Bitcoin HTLC back,
// and Alice refunding BLAKE while Bob's Bitcoin refund is gone would leave one
// side paid and the other claimed.
func (e *Engine) RefundBlake(ctx context.Context, swapID string) (*SettlementResult, error) {
	swap, err := e.load(ctx, swapID)

	if err != nil {
		return nil, err
	}

	if _, err := e.requireRole(swap, "alice", "BLAKE refund"); err != nil {
		return nil, err
	}

	if swap.State != state.BlakeFunded && swap.State != state.BTCRefunded {
		return nil, fmt.Errorf("refund-blake requires state BLAKE_FUNDED or BTC_REFUNDED")
	}

	if swap.State == state.BTCRefunded {
		if err := e.requireConfirmedBTCRefund(ctx, swap); err != nil {
			return nil, err
		}
	}

	if swap.State == state.BlakeFunded {
		if err := e.requireBTCNotLive(ctx, swap); err != nil {
			return nil, err
		}
	}

	recovered, err := e.requireRecoveredBranch(ctx, swap, chain.Blake, htlc.Refund)

	if err != nil {
		return nil, err
	}

	if recovered != nil {
		return e.finishRecovered(ctx, swap, chain.Blake, htlc.Refund, recovered, func(swap *model.Swap) error {
			return swap.Transition(state.BlakeRefunded)
		})
	}

	if err := e.beforeSettlement(ctx, swap, chain.Blake, htlc.Refund); err != nil {
		return nil, err
	}

	if err := contract.VerifyFunding(ctx, e.Blake, swap, chain.Blake); err != nil {
		return nil, err
	}

	derived, err := contract.Derive(ctx, e.Blake, swap, chain.Blake)

	if err != nil {
		return nil, err
	}

	return e.settleAndRecord(ctx, swap, chain.Blake, htlc.Refund, func(destination string) (*settle.Plan, error) {
		return settle.Refund(ctx, e.Blake, settle.Request{
			Chain:       chain.Blake,
			Funding:     chain.Outpoint{TxID: *swap.BlakeFundingTxID, Vout: int64(*swap.BlakeFundingVout)},
			Destination: destination,
			Descriptor:  derived.Descriptor,
			InputSats:   swap.BlakeAmountBaseUnits,
			Wallet:      e.BlakeWallet,
			LockTime:    swap.BlakeTimeout,
		}, e.settlementOptions())
	}, func(swap *model.Swap) error {
		return swap.Transition(state.BlakeRefunded)
	})
}

// Complete closes a swap whose BLAKE claim is confirmed and still active.
//
// The confirmation is re-proved rather than trusted: a swap is not complete
// because a record says so, it is complete because the chain still holds the claim
// that finished it.
func (e *Engine) Complete(ctx context.Context, swapID string) error {
	swap, err := e.load(ctx, swapID)

	if err != nil {
		return err
	}

	if swap.State != state.BlakeClaimed {
		return fmt.Errorf("complete requires state BLAKE_CLAIMED")
	}

	if err := e.requireActiveBlakeClaim(ctx, swap); err != nil {
		return err
	}

	if err := swap.Transition(state.Complete); err != nil {
		return err
	}

	return e.save(ctx, swap)
}

// beforeSettlement runs the caller's pre-settlement report, when it installed one.
//
// It is called once recovery has been ruled out and before the funding proof, which
// is where the reference prints its verification: a settlement the record already
// names has nothing to verify, because verifying it would report the HTLC as spent
// — by the very transaction the record names.
// claimMargin is the number of blocks a claim must leave before the refund
// timelock matures.
func (e *Engine) claimMargin() int64 {
	if e.MinClaimBlocks > 0 {
		return e.MinClaimBlocks
	}

	return DefaultMinClaimBlocks
}

// requireClaimMargin refuses a claim that would reveal the preimage with the
// refund timelock at hand.
//
// The height is read here rather than trusted from a caller: the browser worker
// and resume-all call the engine directly, and a guard that lives in one command
// line is not a guard. A confirmed settlement is exempt, because it is a fact on
// chain; a pending one is not, because re-broadcasting it is still a race.
func (e *Engine) requireClaimMargin(
	ctx context.Context, ch chain.Chain, node Node, timeout int64,
) error {
	if timeout <= 0 {
		return nil
	}

	height, err := node.Height(ctx)

	if err != nil {
		return fmt.Errorf("reading the %s height for a claim: %w", ch, err)
	}

	margin := e.claimMargin()

	if height >= timeout-margin {
		return fmt.Errorf(
			"%s claim refused: height %d is within %d blocks of the refund "+
				"timelock %d, so the claim would race a refund",
			ch, height, margin, timeout,
		)
	}

	return nil
}

// claimIsPublic reports whether the claim this record names is already on the network.
//
// The claim margin exists to stop the first reveal of the preimage inside the refund
// window. Once the claim is confirmed, or is sitting in a mempool, the secret is public
// and the only useful action is to get that same claim mined, so the margin would refuse
// the recovery it exists to allow.
//
// A recorded txid alone is not evidence of that. The candidate is saved before the
// broadcast and kept when the broadcast fails, so a txid with no block hash and no
// mempool entry names a transaction that never reached the network, and the retry is a
// first reveal.
func (e *Engine) claimIsPublic(
	ctx context.Context, swap *model.Swap, ch chain.Chain, node Node, branch htlc.Branch,
) (bool, error) {
	fields := settlementFields(swap, ch, branch)

	if fields.txid == nil || *fields.txid == "" {
		return false, nil
	}

	if fields.blockHash != nil && *fields.blockHash != "" {
		return true, nil
	}

	if node == nil {
		return false, nil
	}

	return node.InMempool(ctx, *fields.txid)
}

func (e *Engine) beforeSettlement(
	ctx context.Context, swap *model.Swap, ch chain.Chain, branch htlc.Branch,
) error {
	if e.BeforeSettlement == nil {
		return nil
	}

	return e.BeforeSettlement(ctx, swap, ch, branch)
}

// finishRecovered records a settlement the chain already holds.
func (e *Engine) finishRecovered(
	ctx context.Context,
	swap *model.Swap,
	ch chain.Chain,
	branch htlc.Branch,
	recovered *recoveredBranch,
	advance func(*model.Swap) error,
) (*SettlementResult, error) {
	result := &SettlementResult{
		Chain:       ch,
		Branch:      branch,
		Pending:     recovered.Pending,
		Recovered:   true,
		Rebroadcast: recovered.Rebroadcast,
		State:       swap.State,
	}

	if recovered.Pending {
		setSettlement(swap, ch, branch, settlementTxID(swap, ch, branch), "", settlementHex(swap, ch, branch))

		result.TxID = settlementTxID(swap, ch, branch)

		return result, nil
	}

	setSettlement(swap, ch, branch, recovered.Spend.TxID, recovered.Spend.BlockHash, settlementHex(swap, ch, branch))

	if err := advance(swap); err != nil {
		return nil, err
	}

	if err := e.save(ctx, swap); err != nil {
		return nil, err
	}

	result.TxID = recovered.Spend.TxID
	result.BlockHash = recovered.Spend.BlockHash
	result.State = swap.State

	return result, nil
}

// requireBTCNotLive refuses a BLAKE refund while Bitcoin's leg could still be claimed.
//
// The record can be behind the chain: Bob may have funded Bitcoin without the
// announcement arriving, and a refund built only from the local record would hand
// Alice her BLAKE collateral back while Bob's sats sit in a contract she can still
// claim. The decision table already refuses this pairing, and the command is not
// allowed to be a second opinion.
func (e *Engine) requireBTCNotLive(ctx context.Context, swap *model.Swap) error {
	observation, err := observe.Observe(ctx, e.BTC, swap, chain.BTC, e.observeConfig(chain.BTC))

	if err != nil {
		return err
	}

	switch observation.Status {
	case observe.Absent:
		return nil
	case observe.Spent:
		if observation.Branch == htlc.Refund {
			return nil
		}

		return fmt.Errorf(
			"SECURITY FAILURE: the Bitcoin HTLC was spent by the %s branch; refusing "+
				"to refund BLAKE", observation.Branch,
		)
	}

	return fmt.Errorf(
		"SECURITY FAILURE: the Bitcoin leg is %s; refusing to refund BLAKE while it "+
			"can still be claimed", observation.Status,
	)
}

// requireConfirmedBTCRefund re-proves Bob's Bitcoin refund on the active chain.
func (e *Engine) requireConfirmedBTCRefund(ctx context.Context, swap *model.Swap) error {
	observation, err := observe.Observe(ctx, e.BTC, swap, chain.BTC, e.observeConfig(chain.BTC))

	if err != nil {
		return err
	}

	if observation.Status != observe.Spent || observation.Branch != htlc.Refund {
		return fmt.Errorf(
			"SECURITY FAILURE: BTC_REFUNDED is not confirmed on the active chain "+
				"(observed %s/%s); refusing to refund BLAKE",
			observation.Status, observation.Branch,
		)
	}

	return nil
}

// requireActiveBlakeClaim re-proves the final BLAKE claim on the active chain.
func (e *Engine) requireActiveBlakeClaim(ctx context.Context, swap *model.Swap) error {
	observation, err := observe.Observe(ctx, e.Blake, swap, chain.Blake, e.observeConfig(chain.Blake))

	if err != nil {
		return err
	}

	if observation.Status != observe.Spent || observation.Branch != htlc.Claim {
		return fmt.Errorf(
			"SECURITY FAILURE: the final BLAKE claim is not confirmed on the active "+
				"chain (observed %s/%s); refusing to complete",
			observation.Status, observation.Branch,
		)
	}

	recorded := settlementTxID(swap, chain.Blake, htlc.Claim)

	if recorded != "" && observation.SpendTxID != recorded {
		return fmt.Errorf(
			"SECURITY FAILURE: the confirmed BLAKE claim is %s, not the recorded %s",
			observation.SpendTxID, recorded,
		)
	}

	return nil
}
