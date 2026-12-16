package client

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gjbrr/blake-swap/pkg/amount"
	"github.com/gjbrr/blake-swap/pkg/model"
	"github.com/gjbrr/blake-swap/pkg/store"
)

// newRecord builds a valid swap record.
func newRecord(t *testing.T, id string) *model.Swap {
	t.Helper()

	record, err := model.New(strings.NewReader(strings.Repeat("ab", 64)), model.NewParams{
		SwapID:       id,
		BlakeAmount:  amount.Blake(1_000_000),
		BTCSats:      25_000,
		BlakeTimeout: 500,
		BTCTimeout:   400,
	})

	if err != nil {
		t.Fatal(err)
	}

	return record
}

// TestEncryptedRoundTrip: the engine's store interface works unchanged over an
// encrypted backend.
func TestEncryptedRoundTrip(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000001")

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	loaded, err := st.Load(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if loaded.SwapID != record.SwapID || loaded.SecretHash != record.SecretHash {
		t.Fatalf("round trip changed the record: %+v", loaded)
	}

	if loaded.BlakeAmountBaseUnits != record.BlakeAmountBaseUnits {
		t.Fatalf("blake amount = %d", loaded.BlakeAmountBaseUnits)
	}

	// What is actually on the storage is ciphertext: the secret must not appear.
	raw, found := kv.Raw(recordPrefix + record.SwapID)

	if !found {
		t.Fatal("the record was not stored")
	}

	if strings.Contains(string(raw), *record.SecretHex) {
		t.Fatal("the swap secret is stored in the clear")
	}

	if strings.Contains(string(raw), record.SwapID) {
		t.Fatal("the record is stored in the clear")
	}
}

// TestWrongPassphraseIsDetectedAtUnlock: the failure must be named where it happened, not
// later when the first record fails to open.
func TestWrongPassphraseIsDetectedAtUnlock(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "right")

	if err != nil {
		t.Fatal(err)
	}

	if err := st.Save(ctx, store.Alice, newRecord(t, "aaaa00000002")); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(ctx, kv, "wrong"); err == nil ||
		!strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("err = %v", err)
	}

	// And the right one still opens.
	reopened, err := Open(ctx, kv, "right")

	if err != nil {
		t.Fatal(err)
	}

	if _, err := reopened.Load(ctx, "aaaa00000002"); err != nil {
		t.Fatal(err)
	}
}

// TestRecordsCannotBeMovedBetweenSlots is the reason the record key is bound into the
// plaintext: NIP-44 authenticates the payload, not the storage key, so without the binding
// a sealed record could be copied to another record's slot and would still open.
func TestRecordsCannotBeMovedBetweenSlots(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "passphrase")

	if err != nil {
		t.Fatal(err)
	}

	first := newRecord(t, "aaaa00000003")
	second := newRecord(t, "aaaa00000004")

	if err := st.Save(ctx, store.Alice, first); err != nil {
		t.Fatal(err)
	}

	if err := st.Save(ctx, store.Alice, second); err != nil {
		t.Fatal(err)
	}

	// Move the first record's ciphertext into the second record's slot.
	sealed, found, err := kv.Get(ctx, recordPrefix+first.SwapID)

	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}

	if err := kv.Put(ctx, recordPrefix+second.SwapID, sealed); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Load(ctx, second.SwapID); err == nil {
		t.Fatal("a sealed record opened under another record's key")
	}
}

// TestTamperingIsDetected: a ciphertext altered on storage must not open.
func TestTamperingIsDetected(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "passphrase")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000005")

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	sealed, _, err := kv.Get(ctx, recordPrefix+record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	// Flip one byte of the payload.
	tampered := append([]byte{}, sealed...)

	if tampered[len(tampered)-1] == 'A' {
		tampered[len(tampered)-1] = 'B'
	} else {
		tampered[len(tampered)-1] = 'A'
	}

	if err := kv.Put(ctx, recordPrefix+record.SwapID, tampered); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Load(ctx, record.SwapID); err == nil {
		t.Fatal("a tampered record opened")
	}
}

// TestListArchiveAndMessages covers the rest of the store interface.
func TestListArchiveAndMessages(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "passphrase")

	if err != nil {
		t.Fatal(err)
	}

	first := newRecord(t, "aaaa00000006")
	second := newRecord(t, "aaaa00000007")

	for _, record := range []*model.Swap{second, first} {
		if err := st.Save(ctx, store.Alice, record); err != nil {
			t.Fatal(err)
		}
	}

	ids, err := st.List(ctx)

	if err != nil {
		t.Fatal(err)
	}

	if len(ids) != 2 || ids[0] != first.SwapID || ids[1] != second.SwapID {
		t.Fatalf("ids = %v", ids)
	}

	// The vault's own metadata must not look like a record.
	for _, id := range ids {
		if strings.Contains(id, "vault") {
			t.Fatalf("the vault metadata is listed as a record: %s", id)
		}
	}

	if err := st.Archive(ctx, store.Alice, first.SwapID); err != nil {
		t.Fatal(err)
	}

	retired, err := st.Retired(ctx, first.SwapID)

	if err != nil || !retired {
		t.Fatalf("retired=%v err=%v", retired, err)
	}

	if _, err := st.Load(ctx, first.SwapID); err == nil {
		t.Fatal("an archived record is still loadable as live")
	}

	sender := strings.Repeat("cd", 32)

	if err := st.SendMessage(ctx, second.SwapID, "offer", sender,
		map[string]any{"type": "offer"}); err != nil {
		t.Fatal(err)
	}

	message, err := st.ReceiveMessage(ctx, second.SwapID, "offer")

	if err != nil {
		t.Fatal(err)
	}

	if message.Sender != sender || message.Body["_nostr_pubkey"] != sender {
		t.Fatalf("message = %+v", message)
	}

	kinds, err := st.ListMessages(ctx, second.SwapID)

	if err != nil || len(kinds) != 1 || kinds[0] != "offer" {
		t.Fatalf("kinds = %v err = %v", kinds, err)
	}
}

// TestNoVaultAndNoPassphrase cover the two ways an unlock fails before any crypto.
func TestNoVaultAndNoPassphrase(t *testing.T) {
	ctx := context.Background()

	if _, err := Open(ctx, NewMemory(), "anything"); err == nil ||
		!strings.Contains(err.Error(), "no vault") {
		t.Fatalf("err = %v", err)
	}

	if _, err := Create(ctx, NewMemory(), ""); err == nil {
		t.Fatal("a vault was created with no passphrase")
	}

	kv := NewMemory()

	exists, err := Exists(ctx, kv)

	if err != nil || exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}

	if _, err := Create(ctx, kv, "passphrase"); err != nil {
		t.Fatal(err)
	}

	if exists, err = Exists(ctx, kv); err != nil || !exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}
}

// TestSealedRecordsDiffer: sealing is randomised, so two saves of the same record produce
// different ciphertext — otherwise an observer could tell when nothing changed.
func TestSealedRecordsDiffer(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "passphrase")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000008")

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	first, _, err := kv.Get(ctx, recordPrefix+record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	second, _, err := kv.Get(ctx, recordPrefix+record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if string(first) == string(second) {
		t.Fatal("two seals of the same record are identical")
	}
}

// TestSaveRefusesARoleChange is the accident this check exists to remove: the sealed
// record is keyed by swap id alone, so a save that changed sides would overwrite one
// participant's record with the other's view of the same swap.
func TestSaveRefusesARoleChange(t *testing.T) {
	ctx := context.Background()
	st, err := Create(ctx, NewMemory(), "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000002")

	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatalf("the first save as Bob failed: %v", err)
	}

	role, err := st.Role(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if role != store.Bob {
		t.Fatalf("recorded role = %q, want bob", role)
	}

	// Saving again as Bob is the normal path.
	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatalf("the second save as Bob failed: %v", err)
	}

	// Saving the same swap as Alice is refused, whichever way round the mistake goes.
	err = st.Save(ctx, store.Alice, record)

	if err == nil {
		t.Fatal("a Bob record was saved as Alice")
	}

	if !strings.Contains(err.Error(), "SECURITY FAILURE") || !strings.Contains(err.Error(), "bob") {
		t.Fatalf("the refusal does not name the recorded role: %v", err)
	}

	// The record itself is untouched by the refused save.
	loaded, err := st.Load(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if loaded.SwapID != record.SwapID {
		t.Fatal("the refused save changed the record")
	}
}

// TestRoleIsRecordedTheOtherWayRound: the same two directions, starting from Alice, so a
// check that only worked for one side cannot pass this.
func TestRoleIsRecordedTheOtherWayRound(t *testing.T) {
	ctx := context.Background()
	st, err := Create(ctx, NewMemory(), "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000003")

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	if err := st.Save(ctx, store.Bob, record); err == nil {
		t.Fatal("an Alice record was saved as Bob")
	}

	if role, _ := st.Role(ctx, record.SwapID); role != store.Alice {
		t.Fatalf("recorded role = %q, want alice", role)
	}
}

// TestRoleOfARecordWrittenBeforeTheTag: a vault written before the role tag existed has
// no tag. Opening it must still work, and the first save records the role — the migration
// is "the next save writes it", not a refused vault.
func TestRoleOfARecordWrittenBeforeTheTag(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000004")

	// Write the record and then remove the tag, which is exactly the shape of an old
	// vault: a sealed record with no role beside it.
	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	if err := kv.Delete(ctx, rolePrefix+record.SwapID); err != nil {
		t.Fatal(err)
	}

	role, err := st.Role(ctx, record.SwapID)

	if err != nil {
		t.Fatal(err)
	}

	if role != "" {
		t.Fatalf("a record with no tag reported role %q", role)
	}

	// The record still loads, and the next save records the role it was saved with.
	if _, err := st.Load(ctx, record.SwapID); err != nil {
		t.Fatalf("a record with no role tag could not be loaded: %v", err)
	}

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatalf("the migrating save failed: %v", err)
	}

	if role, _ := st.Role(ctx, record.SwapID); role != store.Alice {
		t.Fatalf("the migration did not record the role: %q", role)
	}
}

// TestMemoryGetReturnsACopy: Put copies on the way in, so Get must copy on the
// way out; otherwise a caller that mutated the returned ciphertext would rewrite
// what the store holds.
func TestMemoryGetReturnsACopy(t *testing.T) {
	ctx := context.Background()
	store := NewMemory()

	plain := []byte("ciphertext")
	if err := store.Put(ctx, "k", plain); err != nil {
		t.Fatal(err)
	}

	first, found, err := store.Get(ctx, "k")

	if err != nil || !found {
		t.Fatalf("get = %v, %v", found, err)
	}

	first[0] = 'X'

	second, _, _ := store.Get(ctx, "k")

	if string(second) != "ciphertext" {
		t.Fatalf("the store was mutated through a returned slice: %q", second)
	}
}

// verifierFailingKV rejects the verifier write. Under the old order the header had
// already been written by then, which left a vault that reported itself present,
// refused Create and could not be opened.
type verifierFailingKV struct {
	*Memory

	fail bool
}

func (v *verifierFailingKV) Put(ctx context.Context, key string, value []byte) error {
	if v.fail && key == verifierKey {
		return errors.New("quota exceeded")
	}

	return v.Memory.Put(ctx, key, value)
}

// TestCreateLeavesNoHalfVault: the header is the "vault exists" marker and is
// written last. A failure between the two writes must leave something a retry can
// create, not a vault that reports itself present and cannot be opened.
func TestCreateLeavesNoHalfVault(t *testing.T) {
	ctx := context.Background()

	kv := &verifierFailingKV{Memory: NewMemory(), fail: true}

	if _, err := Create(ctx, kv, "passphrase"); err == nil {
		t.Fatal("a creation without a verifier was reported as success")
	}

	if _, err := Open(ctx, kv, "passphrase"); err == nil {
		t.Fatal("a half-created vault opened")
	}

	kv.fail = false

	if _, err := Create(ctx, kv, "passphrase"); err != nil {
		t.Fatalf("the retry could not create the vault: %v", err)
	}
}

// prefixFailingKV rejects writes to keys with one prefix, which is how a full disk or an
// exhausted quota reaches this store: one class of write keeps failing while reads and
// the rest of the store keep working.
type prefixFailingKV struct {
	*Memory

	prefix string
}

func (v *prefixFailingKV) Put(ctx context.Context, key string, value []byte) error {
	if v.prefix != "" && strings.HasPrefix(key, v.prefix) {
		return errors.New("quota exceeded")
	}

	return v.Memory.Put(ctx, key, value)
}

// TestRoleTagFailureDoesNotCommitAnUntaggedRecord: the record used to be written before
// its role tag, so a failed tag left an untagged record that the next save could not see
// and the other participant could overwrite. With the tag first, a failed tag means no
// record at all.
func TestRoleTagFailureDoesNotCommitAnUntaggedRecord(t *testing.T) {
	ctx := context.Background()
	kv := &prefixFailingKV{Memory: NewMemory(), prefix: rolePrefix}

	st, err := Create(ctx, kv, "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000006")

	if err := st.Save(ctx, store.Alice, record); err == nil {
		t.Fatal("a save whose role tag failed was reported as success")
	}

	if _, found := kv.Raw(recordPrefix + record.SwapID); found {
		t.Fatal("a save whose role tag failed committed an untagged record")
	}

	// Nothing for this swap is in the store, so either side may take it: there is no
	// record for the other participant to overwrite.
	kv.prefix = ""

	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatalf("the save after a failed tag write was refused: %v", err)
	}

	if role, _ := st.Role(ctx, record.SwapID); role != store.Bob {
		t.Fatalf("recorded role = %q, want bob", role)
	}
}

// TestRecordFailureRemovesTheRoleTag: the tag is written first, so a failed record write
// has to take it back out. A tag with no record refuses the correct side later, and
// telling an operator there is a record when there is none is worse than the retry.
func TestRecordFailureRemovesTheRoleTag(t *testing.T) {
	ctx := context.Background()
	kv := &prefixFailingKV{Memory: NewMemory(), prefix: recordPrefix}

	st, err := Create(ctx, kv, "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000007")

	if err := st.Save(ctx, store.Alice, record); err == nil {
		t.Fatal("a save whose record failed was reported as success")
	}

	if _, found := kv.Raw(rolePrefix + record.SwapID); found {
		t.Fatal("a failed record write left its role tag behind")
	}

	if _, found := kv.Raw(recordPrefix + record.SwapID); found {
		t.Fatal("a failed record write left a record behind")
	}

	kv.prefix = ""

	if err := st.Save(ctx, store.Bob, record); err != nil {
		t.Fatalf("the store was empty; bob's save was refused: %v", err)
	}
}

// TestStaleRoleTagRefusesTheOtherSide: tag-first is safe because a tag with no record
// still refuses the wrong side. Deleting the record directly leaves the tag, which is
// the shape a crash between a record delete and its tag would produce.
func TestStaleRoleTagRefusesTheOtherSide(t *testing.T) {
	ctx := context.Background()
	kv := NewMemory()

	st, err := Create(ctx, kv, "correct horse battery staple")

	if err != nil {
		t.Fatal(err)
	}

	record := newRecord(t, "aaaa00000008")

	if err := st.Save(ctx, store.Alice, record); err != nil {
		t.Fatal(err)
	}

	if err := kv.Delete(ctx, recordPrefix+record.SwapID); err != nil {
		t.Fatal(err)
	}

	err = st.Save(ctx, store.Bob, record)

	if err == nil || !strings.Contains(err.Error(), "SECURITY FAILURE") {
		t.Fatalf("a stale role tag did not refuse the other side: %v", err)
	}
}
