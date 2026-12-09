package event

import (
	"bytes"
	"encoding/json"
)

// DuplicateKeyError names the object key that appeared twice.
//
// It is an error rather than a resolution because a reader that keeps the last
// value and a reader that keeps the first disagree about the same signed bytes,
// and the reference refuses the document outright.
type DuplicateKeyError struct {
	Key string
}

func (e *DuplicateKeyError) Error() string { return "duplicate JSON key: " + e.Key }

// DuplicateKey scans one JSON document and reports the first object key that
// appears more than once.
//
// encoding/json silently keeps the last value, so a signed content with two
// values of one field means one thing to Go and another to a reader that keeps
// the first. The scan is over the whole document, nested objects included.
func DuplicateKey(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	return scanForDuplicateKeys(decoder)
}

func scanForDuplicateKeys(decoder *json.Decoder) error {
	token, err := decoder.Token()

	if err != nil {
		return err
	}

	delim, ok := token.(json.Delim)

	if !ok {
		return nil
	}

	switch delim {
	case '{':
		seen := map[string]bool{}

		for decoder.More() {
			keyToken, err := decoder.Token()

			if err != nil {
				return err
			}

			key, _ := keyToken.(string)

			if seen[key] {
				return &DuplicateKeyError{Key: key}
			}

			seen[key] = true

			if err := scanForDuplicateKeys(decoder); err != nil {
				return err
			}
		}

		_, err = decoder.Token()

		return err

	case '[':
		for decoder.More() {
			if err := scanForDuplicateKeys(decoder); err != nil {
				return err
			}
		}

		_, err = decoder.Token()

		return err
	}

	return nil
}
