package keys

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// ListingKeyDomain separates a listing key from every other key this package derives. It
// is in the HMAC input rather than in the caller's arguments so that two derivations with
// the same inputs can never collide by accident.
const ListingKeyDomain = "blake-swap-listing-key:"

// ListingKey derives the key that signs one market listing.
//
// The point of a listing key is that a relay reading the book sees one key per listing
// instead of one key per merchant, so two offers by the same person are not linkable from
// the transport's view. The maker's identity appears only when it commits to a trade, in
// the match.
//
// It is derived rather than stored, and the index is the listing's own deal id: the id is
// already in the signed event, so the maker can re-derive the key at any time, and there is
// no counter to lose, back up, or reset. The derivation is HMAC-SHA256 with the identity
// secret as the key, which makes the child independent of the parent in the only direction
// that matters: a listing key reveals nothing about the identity that produced it.
//
// This is not a BIP32 path. The identity is a bare 32-byte Nostr secret with no chain code,
// so there is no BIP32 root to derive from, and a path written over it would be a name that
// does not derive anything.
func ListingKey(identitySecretHex, dealID string) (*Key, error) {
	secret, err := ListingSecret(identitySecretHex, dealID)

	if err != nil {
		return nil, err
	}

	return FromSecret(secret)
}

// ListingSecret is the listing key's raw secret, for a caller that has to hand it to another
// signing path.
func ListingSecret(identitySecretHex, dealID string) ([]byte, error) {
	if dealID == "" {
		return nil, fmt.Errorf("a listing key needs the listing's deal id")
	}

	identity, err := hex.DecodeString(identitySecretHex)

	if err != nil || len(identity) != SecretSize {
		return nil, fmt.Errorf("secret key must be %d bytes of hex", SecretSize)
	}

	//
	// A digest that is zero or at least the group order is not a valid secret. It cannot
	// happen with a real HMAC output except with negligible probability, but "negligible" is
	// a probability, not a guarantee, and a retry costs one hash.
	//
	for attempt := byte(0); attempt < 8; attempt++ {
		mac := hmac.New(sha256.New, identity)
		mac.Write([]byte(ListingKeyDomain))
		mac.Write([]byte(dealID))
		mac.Write([]byte{attempt})

		digest := mac.Sum(nil)

		if _, err := FromSecret(digest); err == nil {
			return digest, nil
		}
	}

	return nil, fmt.Errorf("could not derive a listing key for deal %s", dealID)
}

// ListingSecretHex is ListingSecret as lowercase hex.
func ListingSecretHex(identitySecretHex, dealID string) (string, error) {
	secret, err := ListingSecret(identitySecretHex, dealID)

	if err != nil {
		return "", err
	}

	return hex.EncodeToString(secret), nil
}
