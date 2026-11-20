package swap

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	btcecdsa "github.com/btcsuite/btcd/btcec/v2/ecdsa"

	"github.com/gjbrr/blake-swap/pkg/chain"
)

func witnessSignatureForTest(t *testing.T, hashType byte) (sigHex, pubHex string) {
	t.Helper()

	secret := make([]byte, 32)
	secret[31] = 1

	key, _ := btcec.PrivKeyFromBytes(secret)
	signature := btcecdsa.Sign(key, make([]byte, 32))
	raw := append(signature.Serialize(), hashType)

	return hex.EncodeToString(raw), hex.EncodeToString(key.PubKey().SerializeCompressed())
}

func TestRequireUnifiedFundingSignatures(t *testing.T) {
	unified, pub := witnessSignatureForTest(t, byte(chain.SighashAllUnified))
	legacy, _ := witnessSignatureForTest(t, 0x01)

	ok := &chain.Tx{Vin: []chain.Vin{{Witness: []string{unified, pub}}}}
	if err := requireUnifiedFundingSignatures(ok); err != nil {
		t.Fatal(err)
	}

	bad := &chain.Tx{Vin: []chain.Vin{{Witness: []string{legacy, pub}}}}
	if err := requireUnifiedFundingSignatures(bad); err == nil || !strings.Contains(err.Error(), "not the XBT unified type") {
		t.Fatalf("legacy signature: %v", err)
	}

	none := &chain.Tx{Vin: []chain.Vin{{}}}
	if err := requireUnifiedFundingSignatures(none); err == nil {
		t.Fatal("a witness-less input was accepted")
	}
}

func TestRequireUnifiedFundingSignaturesP2WSH(t *testing.T) {
	sig, _ := witnessSignatureForTest(t, byte(chain.SighashAllUnified))
	preimage := strings.Repeat("44", 32)

	tx := &chain.Tx{Vin: []chain.Vin{{
		Witness: []string{preimage, sig, "01", "5152"},
	}}}

	if err := requireUnifiedFundingSignatures(tx); err != nil {
		t.Fatal(err)
	}
}

func TestRequireLegacyFundingSignatures(t *testing.T) {
	legacy, pub := witnessSignatureForTest(t, 0x01)
	unified, _ := witnessSignatureForTest(t, byte(chain.SighashAllUnified))

	ok := &chain.Tx{Vin: []chain.Vin{{Witness: []string{legacy, pub}}}}
	if err := requireLegacyFundingSignatures(ok); err != nil {
		t.Fatal(err)
	}

	bad := &chain.Tx{Vin: []chain.Vin{{Witness: []string{unified, pub}}}}
	if err := requireLegacyFundingSignatures(bad); err == nil {
		t.Fatal("a unified BTC signature was accepted")
	}
}
