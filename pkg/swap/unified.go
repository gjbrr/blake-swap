package swap

import (
	"encoding/hex"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2/ecdsa"

	"github.com/gjbrr/blake-swap/pkg/chain"
)

// requireUnifiedFundingSignatures proves that every input of an XBT funding
// transaction opted into SIGHASH_UNIFIED.
//
// The taker needs this because a legacy signature over a shared coin is valid
// on Bitcoin too. A signature with the 0x21 type byte commits to the unified
// message and does not verify on Bitcoin. Native XBT coins are already chain
// specific by ancestry, but the wallet signs opted in by default; requiring it
// costs nothing and makes the taker's rule simple.
func requireUnifiedFundingSignatures(tx *chain.Tx) error {
	if tx == nil {
		return fmt.Errorf("no funding transaction")
	}

	if len(tx.Vin) == 0 {
		return fmt.Errorf("the funding transaction has no inputs")
	}

	for index, input := range tx.Vin {
		signature, err := witnessSignature(input.Witness)

		if err != nil {
			return fmt.Errorf("input %d: %w", index, err)
		}

		if signature[len(signature)-1] != byte(chain.SighashAllUnified) {
			return fmt.Errorf(
				"input %d is signed with sighash %#x, not the XBT unified type %#x; "+
					"a shared coin spent this way is valid on Bitcoin",
				index, signature[len(signature)-1], byte(chain.SighashAllUnified),
			)
		}
	}

	return nil
}

// witnessSignature finds the DER signature in one input's witness.
//
// A P2WPKH witness is [signature, pubkey]. A P2WSH witness carries the items
// its script consumes; the signature is the item that parses as DER, and the
// final witness script is skipped.
func witnessSignature(items []string) ([]byte, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no witness; the input is not signed with an opted-in segwit signature")
	}

	for index, item := range items {
		raw, err := hex.DecodeString(item)

		if err != nil || len(raw) < 2 {
			continue
		}

		// The final item of a P2WSH witness is the script, not a signature.
		if index == len(items)-1 && len(items) > 2 {
			continue
		}

		if raw[0] != 0x30 {
			continue
		}

		signature, err := ecdsa.ParseDERSignature(raw[:len(raw)-1])

		if err != nil || signature == nil {
			continue
		}

		return raw, nil
	}

	return nil, fmt.Errorf("no DER signature in the witness")
}
