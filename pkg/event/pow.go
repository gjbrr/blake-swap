package event

import (
	"strconv"
)

// NIP-13 proof of work.
//
// The work is in the id, and the id is the hash of the event without its signature. That is what
// makes this affordable in a browser: the nonce tag is the only thing that changes while mining,
// so each attempt is one hash of a few hundred bytes, and the Schnorr signature is made once at
// the end. A miner that had to re-sign per attempt would cost minutes instead of a second.
//
// The tag is `["nonce", "<counter>", "<target>"]`, which is the shape the NIP defines, so a relay
// that reports the claimed work can read it from the event it refused.

// MaxDifficulty is the most bits an id can be asked to have.
//
// 32 is the point where the whole first half of the id is zero, and a 32-bit target is already
// unreachable in practice; the bound exists so a policy typo is a refusal rather than a hang.
const MaxDifficulty = 32

// DifficultyOfID is the NIP-13 work in an event id: how many leading bits are zero.
//
// It stops at the first character that is not hex, because an id with unreadable bytes has
// demonstrated no work beyond them and pretending otherwise would credit a malformed event.
func DifficultyOfID(id string) int {
	bits := 0

	for i := 0; i < len(id); i++ {
		var nibble int

		switch c := id[i]; {
		case c >= '0' && c <= '9':
			nibble = int(c - '0')
		case c >= 'a' && c <= 'f':
			nibble = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			nibble = int(c-'A') + 10
		default:
			return bits
		}

		if nibble == 0 {
			bits += 4

			continue
		}

		for shift := 3; shift >= 0; shift-- {
			if nibble&(1<<shift) != 0 {
				return bits
			}

			bits++
		}
	}

	return bits
}

// Difficulty is the work in one event's id.
func Difficulty(e Event) int { return DifficultyOfID(e.ID) }

// Mine varies a nonce tag until the event's id has at least bits leading zero bits.
//
// It does not sign and does not need a key: the id does not cover the signature, so the caller
// signs the returned event and `Sign` recomputes the same id. A bits value of zero or less leaves
// the event alone, which is what a caller that does not need work passes.
func Mine(e Event, bits int) (Event, error) {
	if bits <= 0 {
		return e, nil
	}

	if bits > MaxDifficulty {
		return Event{}, refuse("proof of work of %d bits is above the %d an id can carry",
			bits, MaxDifficulty)
	}

	base := e.Tags[:0:0]
	base = append(base, e.Tags...)

	// A previous nonce is dropped rather than incremented: an event mined for one target and
	// re-mined for another must not carry two claims, and the counter starts from zero so the
	// result for a given event and target is the same every time.
	kept := make([][]string, 0, len(base)+1)

	for _, tag := range base {
		if len(tag) > 0 && tag[0] == TagNonce {
			continue
		}

		kept = append(kept, tag)
	}

	target := strconv.Itoa(bits)

	for counter := 0; ; counter++ {
		candidate := e
		candidate.Tags = append(kept[:len(kept):len(kept)],
			[]string{TagNonce, strconv.Itoa(counter), target})

		id, err := candidate.ComputeID()

		if err != nil {
			return Event{}, err
		}

		if DifficultyOfID(id) >= bits {
			candidate.ID = id

			return candidate, nil
		}
	}
}

// CheckWork refuses an event whose id carries less work than a caller requires.
func CheckWork(e Event, bits int) error {
	if bits <= 0 {
		return nil
	}

	if work := Difficulty(e); work < bits {
		return refuse("event carries %d bits of work, %d required", work, bits)
	}

	return nil
}
