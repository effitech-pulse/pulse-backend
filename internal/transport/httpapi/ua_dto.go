package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// uaID запрещает numeric JSON и неканонические/небезопасные bigint.
type uaID int64

func (v *uaID) UnmarshalJSON(raw []byte) error {
	var s string
	if e := json.Unmarshal(raw, &s); e != nil || s == "" || s[0] < '1' || s[0] > '9' {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n <= 0 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	*v = uaID(n)
	return nil
}
func (v uaID) MarshalJSON() ([]byte, error) {
	if v <= 0 {
		return nil, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return json.Marshal(strconv.FormatInt(int64(v), 10))
}

type uaNoticeDTO struct {
	RequestID     *string `json:"request_id"`
	PolicyVersion *string `json:"policy_version"`
}

func (v uaNoticeDTO) validateUA() error {
	if v.RequestID == nil || v.PolicyVersion == nil || strings.TrimSpace(*v.PolicyVersion) == "" || len(*v.PolicyVersion) > 200 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func (v uaNoticeDTO) uaFields() []string { return []string{"request_id", "policy_version"} }

// decodeUAJSON отделён от legacy decoder: один документ, UTF-8, exact поля и дубликаты.
func decodeUAJSON(c *gin.Context, dest interface {
	validateUA() error
	uaFields() []string
}, limit int) (err error) {
	b, e := io.ReadAll(io.LimitReader(c.Request.Body, int64(limit)+1))
	if _, ok := dest.(*uaTaskMutationDTO); ok {
		var fields map[string]json.RawMessage
		if json.Unmarshal(b, &fields) == nil && uaTaskWellsInvalid(fields) {
			defer func() { err = uaBadRequest(err) }()
		}
	}
	if len(b) > limit {
		return domain.UAErrorf(domain.Invalid, "body_too_large")
	}
	if e != nil || !utf8.Valid(b) {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if e = uaJSONValue(d, 0); e != nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if _, e = d.Token(); e != io.EOF {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	var fields map[string]json.RawMessage
	if e = json.Unmarshal(b, &fields); e != nil || fields == nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for k := range fields {
		found := false
		for _, allowed := range dest.uaFields() {
			if k == allowed {
				found = true
			}
		}
		if !found {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if e = d.Decode(dest); e != nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return dest.validateUA()
}
func uaJSONValue(d *json.Decoder, depth int) error {
	if depth > 32 {
		return io.ErrUnexpectedEOF
	}
	t, e := d.Token()
	if e != nil {
		return e
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			t, e = d.Token()
			if e != nil {
				return e
			}
			key, ok := t.(string)
			if !ok || seen[key] {
				return io.ErrUnexpectedEOF
			}
			seen[key] = true
			if e = uaJSONValue(d, depth+1); e != nil {
				return e
			}
		}
	case '[':
		for d.More() {
			if e = uaJSONValue(d, depth+1); e != nil {
				return e
			}
		}
	default:
		return io.ErrUnexpectedEOF
	}
	_, e = d.Token()
	return e
}
