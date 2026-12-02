package event

import (
	"testing"
	"time"

	"github.com/gjbrr/blake-swap/pkg/keys"
)

// TestDifficultyCountsLeadingZeroBits is the whole of NIP-13: the work is read from the id and
// nowhere else.
func TestDifficultyCountsLeadingZeroBits(t *testing.T) {
	cases := []struct {
		id   string
		bits int
	}{
		{"", 0},
		{"f", 0},
		{"0f", 4},
		{"00ff", 8},
		{"0001", 15},
		{"0000", 16},
		{"00000000", 32},
		{"001", 11},
		{"zz", 0},
		{"0z", 4},
	}

	for _, candidate := range cases {
		if got := DifficultyOfID(candidate.id); got != candidate.bits {
			t.Fatalf("DifficultyOfID(%q) = %d, want %d", candidate.id, got, candidate.bits)
		}
	}
}

// TestMineReachesItsTarget: the id has the work, the nonce says what it was aiming at, and the
// signature still verifies over the mined id.
func TestMineReachesItsTarget(t *testing.T) {
	const bits = 12

	built := Event{
		Pubkey:  "",
		Kind:    KindMarketTake,
		Tags:    [][]string{{"d", "0123456789ab"}},
		Content: `{"type":"market-take"}`,
	}

	mined, err := Mine(built, bits)

	if err != nil {
		t.Fatal(err)
	}

	if work := Difficulty(mined); work < bits {
		t.Fatalf("mined id has %d bits, want at least %d", work, bits)
	}

	claimed := ""

	for _, tag := range mined.Tags {
		if len(tag) == 3 && tag[0] == TagNonce {
			claimed = tag[2]
		}
	}

	if claimed != "12" {
		t.Fatalf("the nonce names target %q, want \"12\": %v", claimed, mined.Tags)
	}

	//
	// Mine does not sign, so the pubkey is empty here and Sign would refuse it. The property
	// that matters is that the id is the hash of the tags Mine produced: signing recomputes it,
	// and a recomputation that disagreed would publish an event whose work is not its own.
	//
	recomputed, err := mined.ComputeID()

	if err != nil {
		t.Fatal(err)
	}

	if recomputed != mined.ID {
		t.Fatalf("the mined id is not the event's id: %s vs %s", recomputed, mined.ID)
	}
}

// TestMineIsDeterministic: the same event and target produce the same id, so two runs of one
// client do not disagree about what it published.
func TestMineIsDeterministic(t *testing.T) {
	built := Event{Kind: KindMarketOffer, Tags: [][]string{{"d", "0123456789ab"}}, Content: `{}`}

	first, err := Mine(built, 8)

	if err != nil {
		t.Fatal(err)
	}

	second, err := Mine(built, 8)

	if err != nil {
		t.Fatal(err)
	}

	if first.ID != second.ID || first.Tags[len(first.Tags)-1][1] != second.Tags[len(second.Tags)-1][1] {
		t.Fatalf("mining is not deterministic: %s/%s", first.ID, second.ID)
	}
}

// TestMineReplacesAPreviousNonce: re-mining for a different target carries one claim, not two.
func TestMineReplacesAPreviousNonce(t *testing.T) {
	built := Event{
		Kind:    KindMarketOffer,
		Tags:    [][]string{{"d", "0123456789ab"}, {TagNonce, "999", "4"}},
		Content: `{}`,
	}

	mined, err := Mine(built, 8)

	if err != nil {
		t.Fatal(err)
	}

	nonces := 0

	for _, tag := range mined.Tags {
		if tag[0] == TagNonce {
			nonces++

			if tag[2] != "8" {
				t.Fatalf("the nonce names target %q, want 8", tag[2])
			}
		}
	}

	if nonces != 1 {
		t.Fatalf("%d nonce tags, want one", nonces)
	}
}

// TestMineRefusesAnImpossibleTarget keeps a policy typo a refusal rather than a hang.
func TestMineRefusesAnImpossibleTarget(t *testing.T) {
	built := Event{Kind: KindMarketOffer, Content: `{}`}

	if _, err := Mine(built, MaxDifficulty+1); err == nil {
		t.Fatalf("a %d-bit target was accepted", MaxDifficulty+1)
	}

	unchanged, err := Mine(built, 0)

	if err != nil {
		t.Fatal(err)
	}

	if len(unchanged.Tags) != 0 || unchanged.ID != "" {
		t.Fatal("a zero-bit target changed the event")
	}
}

// TestCheckWorkRefusesWhatMineWouldNot is the receiver's half: a relay or a test can refuse an
// event that carries less work than required, and accepts anything when it requires none.
func TestCheckWorkRefusesWhatMineWouldNot(t *testing.T) {
	built := Event{Kind: KindMarketOffer, Content: `{}`}

	mined, err := Mine(built, 10)

	if err != nil {
		t.Fatal(err)
	}

	// The signature is made by the caller; CheckWork only reads the id, so an unsigned event is
	// enough to test it.
	if err := CheckWork(mined, 10); err != nil {
		t.Fatalf("a mined event was refused: %v", err)
	}

	if err := CheckWork(built, 10); err == nil {
		t.Fatal("an unmined event passed a ten-bit requirement")
	}

	if err := CheckWork(built, 0); err != nil {
		t.Fatalf("a requirement of zero refused an event: %v", err)
	}
}

// TestASignedMinedEventVerifies: mining and signing compose, and the signature covers the nonce
// tag because the id does.
func TestASignedMinedEventVerifies(t *testing.T) {
	signer, err := keys.FromSecretHex(
		"1111111111111111111111111111111111111111111111111111111111111111")

	if err != nil {
		t.Fatal(err)
	}

	built, err := Build(signer.PublicHex(),
		WithContent([]byte(`{"type":"market-take"}`)),
		WithTags([][]string{{"d", "0123456789ab"}}),
		WithKind(KindMarketTake),
		WithCreatedAt(1_700_000_000))

	if err != nil {
		t.Fatal(err)
	}

	mined, err := Mine(built, 8)

	if err != nil {
		t.Fatal(err)
	}

	if err := Sign(&mined, signer); err != nil {
		t.Fatal(err)
	}

	if Difficulty(mined) < 8 {
		t.Fatalf("the signed event has %d bits, want 8", Difficulty(mined))
	}

	if err := Verify(mined, time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatalf("a signed mined event did not verify: %v", err)
	}
}
