package domain

import (
	"encoding/base64"
	"testing"
)

func TestOperatingHistoryCursorBoundsAndCanonical(t *testing.T) {
	valid := base64.RawURLEncoding.EncodeToString([]byte(`{"fingerprint":"abc","offset":1}`))
	offset, e := DecodeOperatingHistoryCursor(valid, "abc", 3)
	if e != nil || offset != 1 {
		t.Fatalf("valid: %d %v", offset, e)
	}
	for _, payload := range []string{`{"fingerprint":"abc","offset":3}`, `{"fingerprint":"abc","offset":9223372036854775807}`, `{"fingerprint":"abc","offset":-1}`, `{"fingerprint":"abc","offset":0}`, `{"fingerprint":"abc","offset":1,"extra":true}`, `{"offset":1,"fingerprint":"abc"}`, `{"fingerprint":"abc","offset":1,"offset":2}`, `{"fingerprint":"other","offset":1}`} {
		raw := base64.RawURLEncoding.EncodeToString([]byte(payload))
		if _, e := DecodeOperatingHistoryCursor(raw, "abc", 3); e == nil {
			t.Fatalf("accepted %s", payload)
		}
	}
	if _, e := DecodeOperatingHistoryCursor(valid+"\n", "abc", 3); e == nil {
		t.Fatal("noncanonical base64 accepted")
	}
}
