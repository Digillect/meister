package oci

import (
	"encoding/json"
	"errors"
	"strings"
)

// OCI objects are extensible, but the fields we consume are case-sensitive.
// Decode via a map because encoding/json matches struct fields ignoring case.
// The caller checks the complete document for duplicate keys with validJSON.
func decodeFields(data []byte, fields map[string]any) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil || object == nil {
		return errors.New("expected a JSON object")
	}

	for key, raw := range object {
		if dest, ok := fields[key]; ok {
			if err := json.Unmarshal(raw, dest); err != nil {
				return err
			}

			continue
		}

		for expected := range fields {
			if strings.EqualFold(key, expected) {
				return errors.New("ambiguous OCI field name")
			}
		}
	}

	return nil
}

func manifestMissing(data []byte) bool {
	var entries []json.RawMessage
	if err := decodeFields(data, map[string]any{"errors": &entries}); err != nil || len(entries) != 1 {
		return false
	}

	var code string
	if err := decodeFields(entries[0], map[string]any{"code": &code}); err != nil {
		return false
	}

	return code == "MANIFEST_UNKNOWN" || code == "NAME_UNKNOWN"
}

func (d *descriptor) UnmarshalJSON(data []byte) error {
	return decodeFields(data, map[string]any{
		"mediaType": &d.MediaType,
		"digest":    &d.Digest,
		"size":      &d.Size,
	})
}
