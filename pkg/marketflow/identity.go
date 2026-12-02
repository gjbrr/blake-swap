package marketflow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/gjbrr/blake-swap/pkg/event"
	"github.com/gjbrr/blake-swap/pkg/keys"
	"github.com/gjbrr/blake-swap/pkg/nostr"
)

// IdentityDomain is the prefix the identity signs when it vouches for a derived key.
//
// The prefix is the point: a signature over a statement this protocol never utters must not
// be usable as a proof here, and a domain tag is the cheapest way to make the signed bytes
// meaningful rather than a blob that happens to verify.
const IdentityDomain = "blake-swap-identity:"

// identityProofMessage is what the identity signs: the domain, the derived key that will
// sign the event, and the event's content without the proof itself.
//
// The derived key is in the message, which is what stops a proof being grafted onto another
// event signed by a different key. The content is everything else the event says, so the
// proof cannot be reused after any field changes.
func identityProofMessage(signerPubkey string, content []byte) []byte {
	sum := sha256.Sum256([]byte(IdentityDomain + signerPubkey + ":" + string(content)))

	return sum[:]
}

// signIdentityProof signs one proof and returns the content field that carries it.
func signIdentityProof(
	identity *nostr.Key, signerPubkey string, content []byte,
) (map[string]any, error) {
	signer, err := keys.FromSecretHex(identity.Secret)

	if err != nil {
		return nil, err
	}

	signature, err := signer.Sign(identityProofMessage(signerPubkey, content))

	if err != nil {
		return nil, err
	}

	return map[string]any{
		"pubkey": identity.Public,
		"sig":    hex.EncodeToString(signature),
	}, nil
}

// verifyIdentityProof checks the identity proof in one decoded content object and returns
// the identity it proves.
//
// It deletes the field from the map as it goes, because everything downstream must see the
// content the proof covers: a reader that left the proof in place would re-serialize bytes
// the identity never signed. When there is no proof the author is the identity, which is how
// every match from before listing keys was signed.
func verifyIdentityProof(content map[string]any, signerPubkey string) (string, error) {
	raw, present := content["identity"]

	if !present {
		if declared, ok := content["maker_identity"].(string); ok && declared != "" {
			return "", fmt.Errorf("content names an identity without a proof")
		}

		return signerPubkey, nil
	}

	object, ok := raw.(map[string]any)

	if !ok {
		return "", fmt.Errorf("identity proof is not an object")
	}

	pubkey, _ := object["pubkey"].(string)
	signatureHex, _ := object["sig"].(string)

	if len(pubkey) != 64 || len(signatureHex) != 128 {
		return "", fmt.Errorf("identity proof is not a 64-character key and a 128-character signature")
	}

	signature, err := hex.DecodeString(signatureHex)

	if err != nil {
		return "", fmt.Errorf("identity proof signature is not hex")
	}

	delete(content, "identity")

	covered, err := event.CanonicalJSON(content)

	if err != nil {
		return "", err
	}

	valid, err := keys.VerifySchnorr(pubkey, identityProofMessage(signerPubkey, covered), signature)

	if err != nil {
		return "", fmt.Errorf("identity proof could not be checked: %w", err)
	}

	if !valid {
		return "", fmt.Errorf("SECURITY FAILURE: identity proof does not verify")
	}

	if declared, ok := content["maker_identity"].(string); ok && declared != "" && declared != pubkey {
		return "", fmt.Errorf("SECURITY FAILURE: identity proof names a different identity")
	}

	return pubkey, nil
}
