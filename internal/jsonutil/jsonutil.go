// Package jsonutil provides strict JSON decoding, canonical hashing, and identifier validation.
package jsonutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	DeviceIDPattern    = regexp.MustCompile(`^[1-9a-z][0-9a-z]{0,31}$`)
	WorkspaceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// StrictDecode decodes a single JSON value with unknown fields rejected.
func StrictDecode(data []byte, v any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

// ValidText validates a non-empty trimmed UTF-8 string within maxLen runes without control characters.
func ValidText(s string, maxLen int) bool {
	return s != "" &&
		utf8.ValidString(s) &&
		utf8.RuneCountInString(s) <= maxLen &&
		strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, unicode.IsControl) < 0
}

func ValidDeviceID(id string) bool {
	return DeviceIDPattern.MatchString(id)
}

func ValidWorkspaceID(id string) bool {
	return WorkspaceIDPattern.MatchString(id)
}

// CanonicalSHA256 normalizes arbitrary JSON into deterministic sorted-key encoding
// and returns its lowercase hex SHA-256 digest.
func CanonicalSHA256(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return "", errors.New("unexpected trailing JSON")
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
