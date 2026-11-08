package httpapi

import (
	"strconv"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// fileSavedCheckDTO сохраняет публичный string well_id и общий typed UploadResult.
type fileSavedCheckDTO struct {
	ID          string              `json:"id"`
	JobID       string              `json:"job_id"`
	WellID      string              `json:"well_id"`
	SourceKind  string              `json:"source_kind"`
	Start       time.Time           `json:"start"`
	End         time.Time           `json:"end"`
	CreatedAt   time.Time           `json:"created_at"`
	InputSHA256 string              `json:"input_sha256"`
	PointsCount int                 `json:"points_count"`
	Resolution  string              `json:"resolution"`
	Result      domain.UploadResult `json:"result"`
}
type fileJobResultDTO struct {
	JobID string            `json:"job_id"`
	Check fileSavedCheckDTO `json:"check"`
}

func fileResultDTO(v domain.FileSavedCheck) fileJobResultDTO {
	return fileJobResultDTO{v.JobID, fileSavedCheckDTO{v.ID, v.JobID, strconv.FormatInt(v.WellID, 10), v.SourceKind, v.Start, v.End, v.CreatedAt, v.InputSHA256, v.PointsCount, v.Resolution, v.Result}}
}
