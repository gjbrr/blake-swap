//go:build !js

package localwallet

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"git.smesh.lol/tinywallet/pkg/bech32"
)

// TestConcurrentHeadsKeepTheUTXOSpacesApart is the provenance check for two
// chains that share a genesis and a block format.
//
// XBT is a fork: same genesis, same magic, same transaction encoding. A test
// that only compares parameters cannot show that a coin on one chain is not a
// coin on the other. This one starts from two real, distinct UTXOs, one per
// node, at almost the same height, pays both to the *same* witness script, and
// then tries to spend each outpoint on the other chain.
//
// What it proves: at a concurrent best chain head, the two nodes have disjoint
// UTXO sets, so a transaction manufactured from one chain's output is refused
// by the other as missing inputs — even though the output script and the
// transaction encoding are identical. The signature-policy half of the fork is
// covered by the engine's unified/legacy guards (pkg/swap/unified_test.go): a
// chain cannot be made to accept the other's signature rules by sharing bytes.
func TestConcurrentHeadsKeepTheUTXOSpacesApart(t *testing.T) {
	if testing.Short() {
		t.Skip("the provenance check needs the regtest rig")
	}

	if os.Getenv("NOSTRINO_RIG") != "1" {
		t.Skip("NOSTRINO_RIG is not set, and this test needs the regtest rig")
	}

	btc := chainHead(t, "btc")
	blake := chainHead(t, "blake")

	// The two chains have independent block rates, so "concurrent" cannot mean
	// equal heights. It means each node is at its own best head, with no headers
	// still to verify, and the two heads are of the same moment rather than one
	// node replaying an old chain.
	for name, head := range map[string]chainInfo{"btc": btc, "blake": blake} {
		if head.Blocks != head.Headers {
			t.Fatalf("%s is not at its best head: %d blocks of %d headers",
				name, head.Blocks, head.Headers)
		}
	}

	if diff := btc.Time - blake.Time; diff < -1800 || diff > 1800 {
		t.Fatalf("the heads are not concurrent: btc %d, blake %d (unix time)", btc.Time, blake.Time)
	}

	t.Logf("concurrent heads: btc %d at %d, blake %d at %d",
		btc.Blocks, btc.Time, blake.Blocks, blake.Time)

	// The same anyone-can-spend witness script on both chains. It stands in for
	// the swap's HTLC output: what matters here is that the output is real, is
	// isolated on its own chain, and is described by identical bytes on both.
	witnessScript := []byte{0x51} // OP_TRUE
	scriptHash := sha256.Sum256(witnessScript)

	address, err := bech32.EncodeSegwit("bcrt", 0, scriptHash[:])

	if err != nil {
		t.Fatal(err)
	}

	funded := map[string]*provenanceCoin{}

	for _, name := range []string{"btc", "blake"} {
		coin := fundProvenanceCoin(t, name, address, scriptHash[:])
		funded[name] = coin

		t.Logf("%s: funded %s at %s:%d", name, address, coin.txid, coin.vout)
	}

	if funded["btc"].txid == funded["blake"].txid {
		t.Fatal("the two chains returned the same funding transaction")
	}

	// Both outputs must describe the same script, or the test would be
	// comparing unrelated outputs rather than identical ones on two chains.
	if funded["btc"].scriptHex != funded["blake"].scriptHex {
		t.Fatalf("funding scripts differ: %s / %s",
			funded["btc"].scriptHex, funded["blake"].scriptHex)
	}

	for _, name := range []string{"btc", "blake"} {
		other := "blake"

		if name == "blake" {
			other = "btc"
		}

		coin := funded[name]
		spend := buildAnyoneCanSpend(t, coin, witnessScript)

		accepted := rpc(t, name, "sendrawtransaction", spend)

		t.Logf("%s: its own spend was accepted (%s)", name, shortTxID(accepted))

		// The same bytes against the other chain. The outpoint it names does
		// not exist there, so the only honest answer is a refusal.
		refusal := rpcFailure(t, other, "sendrawtransaction", spend)

		if !strings.Contains(refusal, "missing") && !strings.Contains(refusal, "Missing") {
			t.Fatalf("%s refused %s's spend for the wrong reason: %s", other, name, refusal)
		}

		t.Logf("%s: refused %s's spend (%s)", other, name, firstLine(refusal))
	}

	// Confirm both spends so the test leaves the chains clean and the next run
	// starts from a tip that includes them.
	for _, name := range []string{"btc", "blake"} {
		mineOne(t, name)
	}
}

// provenanceCoin is one funded output.
type provenanceCoin struct {
	txid      string
	vout      uint32
	scriptHex string
	value     int64
}

// fundProvenanceCoin pays the shared witness script on one chain.
func fundProvenanceCoin(t *testing.T, name, address string, wantScript []byte) *provenanceCoin {
	t.Helper()

	const amount = 200_000

	txid := rpc(t, name, "sendtoaddress", address, "0.00200000")

	mineOne(t, name)

	// gettransaction is the wallet's own view, which works without -txindex;
	// decoderawtransaction then gives the output scripts.
	info := rpc(t, name, "gettransaction", txid)

	var walletTx struct {
		Hex string `json:"hex"`
	}

	if err := json.Unmarshal([]byte(info), &walletTx); err != nil {
		t.Fatalf("%s: gettransaction %s: %v", name, txid, err)
	}

	decoded := rpc(t, name, "decoderawtransaction", walletTx.Hex)

	var tx struct {
		Vout []struct {
			N            uint32 `json:"n"`
			ScriptPubKey struct {
				Hex string `json:"hex"`
			} `json:"scriptPubKey"`
		} `json:"vout"`
	}

	if err := json.Unmarshal([]byte(decoded), &tx); err != nil {
		t.Fatalf("%s: decoderawtransaction %s: %v", name, txid, err)
	}

	want := "0020" + hex.EncodeToString(wantScript)

	for _, out := range tx.Vout {
		if out.ScriptPubKey.Hex == want {
			return &provenanceCoin{
				txid: txid, vout: out.N, scriptHex: out.ScriptPubKey.Hex, value: amount,
			}
		}
	}

	t.Fatalf("%s: %s has no output paying the shared script (%s):\n%s", name, txid, want, decoded)

	return nil
}

// buildAnyoneCanSpend builds a witness transaction spending the coin's output
// and paying the same script again. OP_TRUE needs no signature, so the witness
// is the script alone — and the same bytes are valid on either chain's format.
func buildAnyoneCanSpend(t *testing.T, coin *provenanceCoin, witnessScript []byte) string {
	t.Helper()

	txidBytes, err := hex.DecodeString(coin.txid)

	if err != nil {
		t.Fatal(err)
	}

	// Wire order is the reverse of the displayed txid.
	for i, j := 0, len(txidBytes)-1; i < j; i, j = i+1, j-1 {
		txidBytes[i], txidBytes[j] = txidBytes[j], txidBytes[i]
	}

	scriptHash := sha256.Sum256(witnessScript)
	scriptPubKey := append([]byte{0x00, 0x20}, scriptHash[:]...)

	var tx []byte

	tx = binary.LittleEndian.AppendUint32(tx, 2) // version
	tx = append(tx, 0x00, 0x01)                  // marker + flag: a witness transaction

	tx = append(tx, 0x01)         // one input
	tx = append(tx, txidBytes...) // funding txid, wire order
	tx = binary.LittleEndian.AppendUint32(tx, coin.vout)
	tx = append(tx, 0x00)                                 // empty scriptSig
	tx = binary.LittleEndian.AppendUint32(tx, 0xffffffff) // sequence

	tx = append(tx, 0x01) // one output
	tx = binary.LittleEndian.AppendUint64(tx, uint64(coin.value-50_000))
	tx = append(tx, byte(len(scriptPubKey)))
	tx = append(tx, scriptPubKey...)

	// Witness: the stack is the script alone; OP_TRUE needs no arguments.
	tx = append(tx, 0x01)
	tx = append(tx, byte(len(witnessScript)))
	tx = append(tx, witnessScript...)

	tx = binary.LittleEndian.AppendUint32(tx, 0) // locktime

	return hex.EncodeToString(tx)
}

// mineOne confirms the money the test just moved, from the node's own wallet.
func mineOne(t *testing.T, name string) {
	t.Helper()

	address := rpc(t, name, "getnewaddress")

	rpc(t, name, "generatetoaddress", "1", address)
}

// chainInfo is the part of getblockchaininfo this check reads.
type chainInfo struct {
	Blocks  int   `json:"blocks"`
	Headers int   `json:"headers"`
	Time    int64 `json:"time"`
}

// chainHead reads one node's view of its own best head.
func chainHead(t *testing.T, name string) chainInfo {
	t.Helper()

	raw := rpc(t, name, "getblockchaininfo")

	var info chainInfo

	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		t.Fatalf("%s getblockchaininfo: %v", name, err)
	}

	return info
}

// rpcFailure runs a command that is expected to fail and returns the node's words.
func rpcFailure(t *testing.T, name string, args ...string) string {
	t.Helper()

	n := nodes[name]
	full := append([]string{"-datadir=" + n.datadir, "-rpcwallet=rig"}, args...)
	out, err := exec.Command(n.cli, full...).CombinedOutput()

	if err == nil {
		t.Fatalf("%s %v was accepted, and it should not have been", name, args)
	}

	return string(out)
}

// firstLine keeps a node's refusal to one line in the log.
func firstLine(text string) string {
	text = strings.TrimSpace(text)

	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return text[:index]
	}

	return text
}

func shortTxID(txid string) string {
	if len(txid) <= 12 {
		return txid
	}

	return txid[:12] + "…"
}
