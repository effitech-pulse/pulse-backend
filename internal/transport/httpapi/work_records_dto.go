package httpapi

import "github.com/effitech-pulse/pulse-backend/internal/domain"

type workChangeSetDTO struct {
	SchemaVersion string                `json:"schema_version"`
	Rows          []domain.WorkMutation `json:"rows"`
}
type workCommitDTO = passportCommitDTO
type workExportDTO = domain.WorkExportRequest
