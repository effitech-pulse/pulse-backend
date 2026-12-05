package httpapi

import (
	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Server) operatingSourceFieldCatalog(c *gin.Context) error {
	v, e := s.OperatingReports.SourceFieldCatalog(c.Request.Context())
	return respond(c, 200, struct {
		Items []domain.OperatingSourceColumn `json:"items"`
	}{v}, e)
}
