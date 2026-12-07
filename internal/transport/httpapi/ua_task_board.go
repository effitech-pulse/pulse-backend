package httpapi

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaSignedReference(raw string) (int64, error) {
	n, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || strconv.FormatInt(n, 10) != raw {
		return 0, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return n, nil
}
func uaBoardSearch(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	s := strings.TrimSpace(raw)
	if utf8.RuneCountInString(s) > 100 {
		return "", domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return s, nil
}
func uaTaskBoardQuery(c *gin.Context) (url.Values, *int64, string, error) {
	for _, part := range strings.Split(c.Request.URL.RawQuery, "&") {
		key, _, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(key)
		if err == nil && (decoded == "ngdu_id" || decoded == "well_search") {
			if _, err = url.ParseQuery(part); err != nil {
				return nil, nil, "", uaBadRequest(domain.UAErrorf(domain.Invalid, "invalid_request"))
			}
		}
	}
	q, e := url.ParseQuery(c.Request.URL.RawQuery)
	if e != nil {
		return nil, nil, "", domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	var ngdu *int64
	search := ""
	for _, key := range []string{"ngdu_id", "well_search"} {
		if vals, ok := q[key]; ok {
			if len(vals) != 1 || vals[0] == "" {
				return nil, nil, "", uaBadRequest(domain.UAErrorf(domain.Invalid, "invalid_request"))
			}
			if key == "ngdu_id" {
				n, err := uaSignedReference(vals[0])
				if err != nil {
					return nil, nil, "", uaBadRequest(err)
				}
				ngdu = &n
			} else {
				search, e = uaBoardSearch(vals[0])
				if e != nil {
					return nil, nil, "", uaBadRequest(e)
				}
			}
		}
	}
	q, e = uaTaskQuery(c, "view", "employee_id", "status", "due", "limit", "cursor", "ngdu_id", "well_search")
	return q, ngdu, search, e
}

func (s *Server) uaTaskNGDUs(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "view", "employee_id", "search", "limit", "cursor")
	if e != nil {
		return uaBadRequest(e)
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return uaBadRequest(e)
	}
	var employee *int64
	if q.Has("employee_id") {
		var id uaID
		b, _ := json.Marshal(q.Get("employee_id"))
		if e = id.UnmarshalJSON(b); e != nil {
			return uaBadRequest(e)
		}
		employee = uaInt(&id)
	}
	search, e := uaBoardSearch(q.Get("search"))
	if e != nil {
		return uaBadRequest(e)
	}
	out, e := s.UATasks.TaskNGDUs(c.Request.Context(), domain.UATaskNGDUQuery{View: q.Get("view"), EmployeeID: employee, Search: search, Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, out, uaBadRequest(e))
}
