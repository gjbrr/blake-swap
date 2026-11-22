package worker

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	twdomain "git.smesh.lol/tinywallet/pkg/domain"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// headForkable lists the shared pre-fork coins this head can split onto BLAKE.
//
// It is a read: on a network with a scheduled fork it names the candidates the
// operator can choose from; on a network without one (the regtest rig) it says
// so, because there is no shared history to split.
func (d *engineDomain) headForkable(ctx context.Context, request proto.Request) proto.Result {
	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	dom := d.headDomain

	if dom == nil {
		return failed(request.Command, errors.New("no head configured"))
	}

	coins, err := dom.PreForkCoins("blake")

	if err != nil {
		if errors.Is(err, twdomain.ErrNoFork) {
			return proto.Result{
				Command: request.Command, OK: true,
				Text: "no fork is scheduled on this network, so there is no shared history to split",
			}
		}

		return failed(request.Command, err)
	}

	view := proto.HeadForkView{Coins: make([]proto.HeadForkCoin, 0, len(coins)), Forkable: true}

	for _, coin := range coins {
		view.Coins = append(view.Coins, proto.HeadForkCoin{
			Outpoint: coin.Outpoint(),
			Value:    coin.Value,
			Height:   coin.Height,
			Chain:    coin.Chain,
		})
	}

	if len(view.Coins) == 0 {
		return withView(proto.Result{
			Command: request.Command, OK: true,
			Text: "no shared pre-fork coins to split",
		}, view)
	}

	lines := make([]string, 0, len(view.Coins))

	for _, coin := range view.Coins {
		lines = append(lines, fmt.Sprintf("%s  %d sat  height %d", coin.Outpoint, coin.Value, coin.Height))
	}

	return withView(proto.Result{
		Command: request.Command, OK: true,
		Text: strings.Join(lines, "\n"),
	}, view)
}

// headFork splits one shared pre-fork coin onto the BLAKE chain.
//
// The coin's whole value minus the explicit fee is spent to a BLAKE address,
// signed SIGHASH_UNIFIED, so the two halves become independent. `outpoint`
// names the coin (as headForkable prints it); `address` defaults to the head's
// next BLAKE receive address.
func (d *engineDomain) headFork(ctx context.Context, request proto.Request) proto.Result {
	if _, err := d.build(ctx); err != nil {
		return failed(request.Command, err)
	}

	dom := d.headDomain

	if dom == nil {
		return failed(request.Command, errors.New("no head configured"))
	}

	outpoint := strings.TrimSpace(request.Args["outpoint"])

	if outpoint == "" {
		return failed(request.Command, errors.New("a coin outpoint is required"))
	}

	fee, err := optionalUint(request.Args["fee"], 1_000)

	if err != nil {
		return failed(request.Command, err)
	}

	policy := twdomain.SendPolicy{}

	if raw := strings.TrimSpace(request.Args["max_fee"]); raw != "" {
		if policy.MaxFee, err = strconv.ParseUint(raw, 10, 64); err != nil {
			return failed(request.Command, fmt.Errorf("max_fee must be a whole number of satoshis"))
		}
	}

	if raw := strings.TrimSpace(request.Args["max_spend"]); raw != "" {
		if policy.MaxSpend, err = strconv.ParseUint(raw, 10, 64); err != nil {
			return failed(request.Command, fmt.Errorf("max_spend must be a whole number of satoshis"))
		}
	}

	// Resolve the coin's value before it is spent, so the receipt is exact.
	var value uint64

	if coins, listErr := dom.PreForkCoins("blake"); listErr == nil {
		for _, coin := range coins {
			if coin.Outpoint() == outpoint {
				value = coin.Value

				break
			}
		}
	}

	address := strings.TrimSpace(request.Args["address"])

	if address == "" {
		if status, serr := dom.Status("blake"); serr == nil {
			if addresses, aerr := dom.Addresses("blake", false, status.Receive, 1); aerr == nil && len(addresses) == 1 {
				address = addresses[0].Text
			}
		}
	}

	txid, err := dom.Fork("blake", outpoint, address, fee, policy)

	if err != nil {
		return failed(request.Command, err)
	}

	text := fmt.Sprintf("forked %s to %s: %s (%d sat, fee %d)",
		outpoint, address, forkDisplayTxID(txid), value-fee, fee)

	return withView(proto.Result{Command: request.Command, OK: true, Text: text},
		proto.HeadForkResultView{
			TxID: forkDisplayTxID(txid), Address: address, Outpoint: outpoint,
			Value: value - fee, Fee: fee,
		})
}

// optionalUint reads an optional whole-number argument with a default.
func optionalUint(raw string, fallback uint64) (uint64, error) {
	if strings.TrimSpace(raw) == "" {
		return fallback, nil
	}

	value, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)

	if err != nil {
		return 0, fmt.Errorf("%q is not a whole number of satoshis", raw)
	}

	return value, nil
}

// forkDisplayTxID renders a transaction id in display order, as every wallet
// and explorer prints it.
func forkDisplayTxID(txid [32]byte) string {
	reversed := make([]byte, len(txid))

	for index := range txid {
		reversed[len(txid)-1-index] = txid[index]
	}

	return hex.EncodeToString(reversed)
}
