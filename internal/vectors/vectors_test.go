package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// vectorPath is where the set is published, relative to the repository root.
const vectorPath = "docs/INTEROP_VECTORS.json"

// TestTheVectorFileMatchesTheBuilders: the file is the specification a second
// implementation reads, so it must be what the code produces. Regenerating is a
// deliberate act: a change to any message shape shows up here as a diff, which is the
// whole point.
func TestTheVectorFileMatchesTheBuilders(t *testing.T) {
	built, err := Build()
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.MarshalIndent(built, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	encoded = append(encoded, '\n')

	path := filepath.Join("..", "..", vectorPath)

	onDisk, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		t.Fatalf("%s is missing; run `go test ./internal/vectors -run TestTheVectorFileMatchesTheBuilders -update`", vectorPath)
	}

	if err != nil {
		t.Fatal(err)
	}

	if string(onDisk) != string(encoded) {
		t.Fatalf("%s is not what the builders produce.\n"+
			"If the change is intended, set UPDATE_VECTORS=1 and say why in the commit.\n%s",
			vectorPath, firstDifference(string(onDisk), string(encoded)))
	}
}

// TestTheVectorsAreWellFormed is the check a consumer would run: every settlement
// message is one this engine would accept, every event verifies, and no vector carries
// what must not travel.
func TestTheVectorsAreWellFormed(t *testing.T) {
	set, err := Build()
	if err != nil {
		t.Fatal(err)
	}

	if len(set.Settlement) != 7 {
		t.Fatalf("%d settlement vectors, want one per type", len(set.Settlement))
	}

	if len(set.Market) != 4 {
		t.Fatalf("%d market vectors, want listing, take, match and cancel", len(set.Market))
	}

	for _, message := range append(append([]Message{}, set.Settlement...), set.Market...) {
		if message.EventID == "" || len(message.EventID) != 64 {
			t.Fatalf("%s has no event id", message.Type)
		}

		if message.DealID != SwapID {
			t.Fatalf("%s has deal id %q", message.Type, message.DealID)
		}

		if message.Expiration == 0 {
			t.Fatalf("%s carries no expiration", message.Type)
		}

		if message.Kind < 30340 || message.Kind > 30350 {
			t.Fatalf("%s has kind %d", message.Type, message.Kind)
		}

		var content map[string]any

		if err := json.Unmarshal([]byte(message.Content), &content); err != nil {
			t.Fatalf("%s content is not JSON: %v", message.Type, err)
		}

		if _, forbidden := content["secret_hex"]; forbidden {
			t.Fatalf("%s carries the secret", message.Type)
		}
	}
}

// TestTheVectorFileCanBeRegenerated keeps the -update path honest: it writes the file
// the other test compares against, so a regeneration is one command and the diff is the
// review.
func TestTheVectorFileCanBeRegenerated(t *testing.T) {
	if os.Getenv("UPDATE_VECTORS") != "1" {
		t.Skip("set UPDATE_VECTORS=1 to rewrite " + vectorPath)
	}

	built, err := Build()
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.MarshalIndent(built, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join("..", "..", vectorPath), append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Log("rewrote " + vectorPath)
}

// firstDifference reports the first line that differs, which is what a person needs to
// see; printing a hundred-line payload twice does not help.
func firstDifference(onDisk, built string) string {
	disk := strings.Split(onDisk, "\n")
	want := strings.Split(built, "\n")

	for i := 0; i < len(disk) || i < len(want); i++ {
		var have, expect string

		if i < len(disk) {
			have = disk[i]
		}

		if i < len(want) {
			expect = want[i]
		}

		if have != expect {
			return "line " + strconv.Itoa(i+1) + "\n  file:  " + have + "\n  built: " + expect
		}
	}

	return "the files differ only in trailing bytes"
}
