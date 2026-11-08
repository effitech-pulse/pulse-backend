package domain

import "time"

// StandSeedCheckCapture binds immutable local bytes to one current well/period/pin.
// Internal CLI only; no HTTP route or trusted-client authentication shortcut.
type StandSeedCheckCapture struct {
	WellID int64             `json:"well_id"`
	Start  time.Time         `json:"start"`
	End    time.Time         `json:"end"`
	Input  CohortFrozenInput `json:"input"`
	Pin    ExecutionPin      `json:"pin"`
}

func (c StandSeedCheckCapture) Validate(well int64, in CheckInput) error {
	i := c.Input.Identity
	if c.WellID != well || !c.Start.Equal(in.Start) || !c.End.Equal(in.End) || c.End.Sub(c.Start) != 60*24*time.Hour || c.Pin.Validate() != nil || i.SourceKind != "cohort_snapshot" || !fileInputID.MatchString(i.InputSnapshotID) || !ValidFileSHA256(i.FingerprintSHA256) || len(c.Input.Canonical) == 0 || len(c.Input.Canonical) > 50<<20 || i.CanonicalBytes != int64(len(c.Input.Canonical)) || i.CanonicalSHA256 != FileSHA256(c.Input.Canonical) || c.Input.Rows <= 0 {
		return NewError(Invalid, "invalid_stand_capture")
	}
	return nil
}

// StandSeedModelMember describes a durable archive or an explicit no-compute outcome.
type StandSeedModelMember struct {
	Bounds            TelemetryBounds     `json:"bounds"`
	Watermark         *time.Time          `json:"watermark"`
	Start             time.Time           `json:"start"`
	End               time.Time           `json:"end"`
	RawGzipSHA256     string              `json:"raw_gzip_sha256"`
	PreparationSHA256 string              `json:"preparation_sha256"`
	Well              Well                `json:"well"`
	RequestID         string              `json:"request_id"`
	Input             PinnedInputIdentity `json:"input"`
	RawSHA256         string              `json:"raw19_sha256"`
	GzipSHA256        string              `json:"gzip_sha256"`
	Rows              int                 `json:"rows"`
	Resolution        string              `json:"resolution"`
	Status            string              `json:"status"`
	Reason            string              `json:"reason"`
}
type StandSeedCaptureManifest struct {
	Version            int                    `json:"version"`
	TargetID           string                 `json:"target_id"`
	PlanSHA256         string                 `json:"plan_sha256"`
	CohortSHA256       string                 `json:"cohort_sha256"`
	RecipeSHA256       string                 `json:"recipe_sha256"`
	PreparationSources map[string]string      `json:"preparation_sources"`
	Pin                ExecutionPin           `json:"execution_pin"`
	Start              time.Time              `json:"start"`
	End                time.Time              `json:"end"`
	Members            []StandSeedModelMember `json:"members"`
}
type StandSeedModelCheckpoint struct {
	RequestID     string        `json:"request_id"`
	InputSHA256   string        `json:"input_sha256"`
	ManualCheckID string        `json:"manual_check_id"`
	Outcome       CohortOutcome `json:"outcome"`
}
type StandSeedModelReport struct {
	Completed    int `json:"completed"`
	Remaining    int `json:"remaining"`
	Scored       int `json:"scored"`
	Errors       int `json:"errors"`
	Insufficient int `json:"insufficient"`
	// Scientific acceptance remains external; no synthetic truth enters model inputs.
	ScientificStatus string `json:"scientific_status"`
}

// StandSeedModelProgressEntry is a bounded receipt index, not a copied ML payload.
type StandSeedModelProgressEntry struct {
	WellID      int64
	RequestID   string
	InputSHA256 string
	Status      string
}

// StandSeedPublicationAttempt commits one immutable desired saved snapshot.
type StandSeedPublicationAttempt struct {
	SnapshotSHA256      string `json:"snapshot_sha256"`
	Attempt             int    `json:"attempt"`
	PreviousFailedRunID int64  `json:"previous_failed_run_id"`
}
type StandSeedRunAdmission struct {
	Publication          StandSeedPublicationAttempt `json:"publication"`
	PublicationRequestID string                      `json:"publication_request_id"`
	ActorAccountID       int64                       `json:"actor_account_id"`
}
type StandSeedRunAdmissionReceipt struct {
	TargetID      string                `json:"target_id"`
	RequestID     string                `json:"request_id"`
	Admission     StandSeedRunAdmission `json:"admission"`
	RunID         int64                 `json:"run_id"`
	CohortVersion string                `json:"cohort_version"`
}
