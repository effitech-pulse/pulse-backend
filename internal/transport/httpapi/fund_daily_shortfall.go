package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strconv"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/gin-gonic/gin"
)

func fundDailyQuery(c *gin.Context) (domain.FundDailyQuery, error) {
	out := domain.FundDailyQuery{Sort: "desc"}
	bad := validation("daily_shortfall_invalid_query")
	q, e := url.ParseQuery(c.Request.URL.RawQuery)
	if e != nil {
		return out, bad
	}
	for k, v := range q {
		if len(v) != 1 || v[0] == "" {
			return out, bad
		}
		switch k {
		case "date", "department_id", "sort":
		default:
			return out, bad
		}
	}
	out.Date = q.Get("date")
	if q.Has("sort") {
		out.Sort = q.Get("sort")
	}
	if q.Has("department_id") {
		raw := q.Get("department_id")
		id, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || strconv.FormatInt(id, 10) != raw {
			return out, bad
		}
		out.DepartmentID = &id
	}
	if e = service.ValidateFundDailyQuery(out, time.Now()); e != nil {
		return out, e
	}
	return out, nil
}
func (s *Server) fundDailyShortfall(c *gin.Context) error {
	c.Header("Cache-Control", "private, no-store")
	q, e := fundDailyQuery(c)
	if e != nil {
		return dailyFlowError(c, e)
	}
	if s.DailyFlow == nil {
		return dailyFlowError(c, domain.NewError(domain.Unavailable, "daily_flow_unavailable"))
	}
	ctx := c.Request.Context()
	if token, _ := c.Cookie(sessionCookie); token != "" {
		sum := sha256.Sum256([]byte(token))
		ctx = domain.WithFundDailySessionHash(ctx, hex.EncodeToString(sum[:]))
	}
	raw, e := s.DailyFlow.ReadFundJSON(ctx, q)
	if e != nil {
		return dailyFlowError(c, e)
	}
	c.Data(200, "application/json", raw)
	return nil
}
