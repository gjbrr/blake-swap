package chainarchive

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"

	"git.smesh.lol/nostrino/pkg/btcwire"
	"git.smesh.lol/nostrino/pkg/crypto/chainhash"
	"git.smesh.lol/nostrino/pkg/neutrino"
)

// fixture builds a small but real store: an anchor, three linked headers, the
// filter-header chain and three filters, each committed to by its header.
func fixture(t *testing.T) (*neutrino.Memory, []byte) {
	t.Helper()

	store := neutrino.NewMemory()

	anchor := neutrino.Anchor{
		Height:       0,
		BlockHash:    chainhash.Hash{'a', 0},
		FilterHeight: -1,
	}

	if err := store.SetAnchor(anchor); err != nil {
		t.Fatalf("anchor: %v", err)
	}

	headers := []btcwire.BlockHeader{
		{PrevBlock: anchor.BlockHash, MerkleRoot: chainhash.Hash{1}, Timestamp: 1, Bits: 1, Nonce: 1},
		{MerkleRoot: chainhash.Hash{2}, Timestamp: 2, Bits: 1, Nonce: 2},
		{MerkleRoot: chainhash.Hash{3}, Timestamp: 3, Bits: 1, Nonce: 3},
	}

	headers[1].PrevBlock = headers[0].BlockHash()
	headers[2].PrevBlock = headers[1].BlockHash()

	if err := store.PutHeaders(1, headers); err != nil {
		t.Fatalf("headers: %v", err)
	}

	// The first filter-header batch begins at zero, as a store whose anchor
	// trusts no filter header must.
	var (
		hashes []chainhash.Hash
		values []chainhash.Hash
		prev   chainhash.Hash
	)

	filterHashes := map[uint32]chainhash.Hash{}
	filterData := map[uint32][]byte{}

	for height := uint32(0); height <= 3; height++ {
		data := []byte{byte(height), 0x01, 0x02}
		hash := chainhash.DoubleHashH(data)

		filterHashes[height] = hash
		filterData[height] = data

		header := btcwire.FilterHeader(hash, prev)
		hashes = append(hashes, hash)
		values = append(values, header)
		prev = header
	}

	if err := store.PutFilterHeaders(0, hashes, values); err != nil {
		t.Fatalf("filter headers: %v", err)
	}

	for height := uint32(1); height <= 3; height++ {
		header, _ := store.Header(height)

		if err := store.PutFilter(
			height, header.BlockHash(), filterHashes[height], filterData[height],
		); err != nil {
			t.Fatalf("filter %d: %v", height, err)
		}
	}

	genesis := headers[0].SerializeAll()

	return store, genesis
}

func TestRoundTrip(t *testing.T) {
	store, _ := fixture(t)

	snapshot, err := Capture("btc", "regtest", store)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	if snapshot.Tip() != 3 || len(snapshot.Headers) != 3 ||
		len(snapshot.FilterHeaders) != 4 || len(snapshot.Filters) != 3 {
		t.Fatalf("captured %s, tip %d", snapshot.Counts(), snapshot.Tip())
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		t.Fatalf("encode: %v", err)
	}

	decoded, err := Decode(&encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	if decoded.Chain != "btc" || decoded.Network != "regtest" {
		t.Fatalf("decoded %q/%q", decoded.Chain, decoded.Network)
	}

	restored := neutrino.NewMemory()

	if err := decoded.Apply(restored); err != nil {
		t.Fatalf("apply: %v", err)
	}

	update, _, ok := restored.HeaderTip()
	if !ok || update != 3 {
		t.Fatalf("restored header tip %d, %v", update, ok)
	}

	for height := uint32(1); height <= 3; height++ {
		want, _ := store.Filter(height)
		got, ok := restored.Filter(height)

		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("filter %d differs after the round trip", height)
		}
	}
}

func TestApplyRefusesANonEmptyStore(t *testing.T) {
	store, _ := fixture(t)

	snapshot, err := Capture("btc", "regtest", store)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	other, _ := fixture(t)

	if err := snapshot.Apply(other); err == nil ||
		!strings.Contains(err.Error(), "not empty") {
		t.Fatalf("apply into a used store: %v", err)
	}
}

func TestDecodeRefusesSomethingElse(t *testing.T) {
	if _, err := Decode(strings.NewReader("this is not a chain snapshot")); err == nil {
		t.Fatal("a text file decoded as a snapshot")
	}
}

func TestDecodeRefusesAnImpossibleCount(t *testing.T) {
	store, _ := fixture(t)

	snapshot, err := Capture("btc", "regtest", store)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		t.Fatalf("encode: %v", err)
	}

	raw := encoded.Bytes()

	// The first count follows the magic (8), two names (2+3 each) and the
	// anchor (4+32+4+32): find it and make it absurd.
	offset := 8 + 2 + 3 + 2 + 7 + 4 + 32 + 4 + 32

	for index := offset; index < offset+4; index++ {
		raw[index] = 0xff
	}

	if _, err := Decode(bytes.NewReader(raw)); err == nil ||
		!strings.Contains(err.Error(), "above the") {
		t.Fatalf("an impossible count decoded: %v", err)
	}
}

// TestVerifyRefusesABrokenChain: a restore clears the live store before it
// applies, so a snapshot that does not link has to be refused while the chain is
// still there.
func TestVerifyRefusesABrokenChain(t *testing.T) {
	store, _ := fixture(t)

	snapshot, err := Capture("btc", "regtest", store)

	if err != nil {
		t.Fatal(err)
	}

	if err := snapshot.Verify(); err != nil {
		t.Fatalf("a captured snapshot did not verify: %v", err)
	}

	broken := *snapshot
	broken.Headers = append([]Header(nil), snapshot.Headers...)
	broken.Headers[1].Raw = snapshot.Headers[2].Raw

	if err := broken.Verify(); err == nil {
		t.Fatal("a header that does not link to its predecessor verified")
	}

	skipped := *snapshot
	skipped.Headers = append([]Header(nil), snapshot.Headers...)
	skipped.Headers[1].Height += 5

	if err := skipped.Verify(); err == nil {
		t.Fatal("a height gap verified")
	}
}

// TestDecodeDoesNotReserveAnUntrustedCount: the count is read before a single record is,
// so allocating it in full lets an eighty-byte file reserve hundreds of megabytes before
// the first read fails.
func TestDecodeDoesNotReserveAnUntrustedCount(t *testing.T) {
	store, _ := fixture(t)

	snapshot, err := Capture("btc", "regtest", store)

	if err != nil {
		t.Fatalf("capture: %v", err)
	}

	var encoded bytes.Buffer

	if err := snapshot.Encode(&encoded); err != nil {
		t.Fatalf("encode: %v", err)
	}

	raw := encoded.Bytes()

	offset := 8 + 2 + 3 + 2 + 7 + 4 + 32 + 4 + 32

	binary.BigEndian.PutUint32(raw[offset:offset+4], MaxHeaders)

	truncated := raw[:offset+4]

	var before, after runtime.MemStats

	runtime.GC()
	runtime.ReadMemStats(&before)

	if _, err := Decode(bytes.NewReader(truncated)); err == nil {
		t.Fatal("a count with no records decoded")
	}

	runtime.ReadMemStats(&after)

	if used := after.TotalAlloc - before.TotalAlloc; used > 8<<20 {
		t.Fatalf("decode reserved %d bytes for a count with no records", used)
	}
}
