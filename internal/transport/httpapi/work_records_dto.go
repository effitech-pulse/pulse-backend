package httpapi

import "github.com/effitech-pulse/pulse-backend/internal/domain"

type workChangeSetDTO struct {
	SchemaVersion string                `json:"schema_version"`
	Rows          []domain.WorkMutation `json:"rows"`
}
type workCommitDTO = passportCommitDTO
type workExportDTO = domain.WorkExportRequest

// workProblemDTO keeps retired preview recovery typed and separate from passport errors.
type workProblemDTO struct {
	Code    string               `json:"code"`
	Message string               `json:"message"`
	Detail  workProblemDetailDTO `json:"detail"`
}
type workProblemDetailDTO struct {
	Issues    []domain.PassportIssue `json:"issues,omitempty"`
	ReceiptID *domain.PassportID     `json:"receipt_id,omitempty"`
}
