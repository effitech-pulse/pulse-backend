package domain

import (
	"encoding/json"
	"time"
)

const WorkSchemaVersion = "work-history-v1"

type WorkContent struct {
	Kind            string           `json:"kind"`
	StartedOn       *PassportDate    `json:"started_on"`
	CompletedOn     *PassportDate    `json:"completed_on"`
	DurationHours   *PassportDecimal `json:"duration_hours"`
	Description     string           `json:"description"`
	Result          *string          `json:"result"`
	Performer       *string          `json:"performer"`
	SourceReference *string          `json:"source_reference"`
}
type WorkEquipment struct {
	Slot                 PassportSlot  `json:"slot"`
	TargetInstallationID *PassportID   `json:"target_installation_id,omitempty"`
	OldInstallationID    *PassportID   `json:"old_installation_id,omitempty"`
	NewInstallationID    *PassportID   `json:"new_installation_id,omitempty"`
	PassportEventID      *PassportID   `json:"passport_event_id,omitempty"`
	OldModel             *string       `json:"old_model"`
	OldSerial            *string       `json:"old_serial"`
	NewModel             *string       `json:"new_model"`
	NewSerial            *string       `json:"new_serial"`
	AppliedSnapshot      *PassportDiff `json:"applied_snapshot,omitempty"`
}

// WorkEquipmentPatch сохраняет omission/null/value документных snapshots.
type WorkEquipmentPatch struct {
	Slot                 PassportSlot  `json:"slot"`
	TargetInstallationID *PassportID   `json:"target_installation_id,omitempty"`
	OldInstallationID    *PassportID   `json:"old_installation_id,omitempty"`
	NewInstallationID    *PassportID   `json:"new_installation_id,omitempty"`
	PassportEventID      *PassportID   `json:"passport_event_id,omitempty"`
	OldModel             Field[string] `json:"old_model"`
	OldSerial            Field[string] `json:"old_serial"`
	NewModel             Field[string] `json:"new_model"`
	NewSerial            Field[string] `json:"new_serial"`
	AppliedSnapshot      *PassportDiff `json:"applied_snapshot,omitempty"`
}

func (p WorkEquipmentPatch) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Slot                 PassportSlot     `json:"slot"`
		TargetInstallationID *PassportID      `json:"target_installation_id,omitempty"`
		OldInstallationID    *PassportID      `json:"old_installation_id,omitempty"`
		NewInstallationID    *PassportID      `json:"new_installation_id,omitempty"`
		PassportEventID      *PassportID      `json:"passport_event_id,omitempty"`
		OldModel             *json.RawMessage `json:"old_model,omitempty"`
		OldSerial            *json.RawMessage `json:"old_serial,omitempty"`
		NewModel             *json.RawMessage `json:"new_model,omitempty"`
		NewSerial            *json.RawMessage `json:"new_serial,omitempty"`
		AppliedSnapshot      *PassportDiff    `json:"applied_snapshot,omitempty"`
	}{p.Slot, p.TargetInstallationID, p.OldInstallationID, p.NewInstallationID, p.PassportEventID, passportFieldJSON(p.OldModel), passportFieldJSON(p.OldSerial), passportFieldJSON(p.NewModel), passportFieldJSON(p.NewSerial), p.AppliedSnapshot})
}

type WorkRecord struct {
	ID              PassportID       `json:"id,omitempty"`
	WellID          PassportID       `json:"well_id"`
	Revision        PassportRevision `json:"revision"`
	State           string           `json:"state"`
	SourceNamespace string           `json:"source_namespace"`
	SourceRecordKey string           `json:"source_record_key"`
	Origin          string           `json:"origin"`
	Effect          string           `json:"effect"`
	WorkContent
	Equipment         *WorkEquipment `json:"equipment,omitempty"`
	EquipmentRedacted bool           `json:"equipment_redacted"`
	CreateFingerprint string         `json:"-"`
	RecordedAt        time.Time      `json:"recorded_at"`
	Actor             *PassportActor `json:"actor"`
	InputChannel      PassportSource `json:"input_channel"`
}
type WorkMutation struct {
	RowKey               string                 `json:"row_key"`
	Action               string                 `json:"action"`
	Intent               string                 `json:"intent"`
	WorkID               *PassportID            `json:"work_id,omitempty"`
	ExpectedRevision     PassportRevision       `json:"expected_revision"`
	WellID               PassportID             `json:"well_id"`
	ExpectedWellRevision PassportRevision       `json:"expected_well_revision"`
	SourceNamespace      string                 `json:"source_namespace"`
	SourceRecordKey      string                 `json:"source_record_key"`
	Kind                 Field[string]          `json:"kind"`
	StartedOn            Field[PassportDate]    `json:"started_on"`
	CompletedOn          Field[PassportDate]    `json:"completed_on"`
	DurationHours        Field[PassportDecimal] `json:"duration_hours"`
	Description          Field[string]          `json:"description"`
	Result               Field[string]          `json:"result"`
	Performer            Field[string]          `json:"performer"`
	SourceReference      Field[string]          `json:"source_reference"`
	Equipment            *WorkEquipmentPatch    `json:"equipment,omitempty"`
	Replacement          *PassportMutation      `json:"replacement,omitempty"`
	Reason               string                 `json:"reason"`
}

// MarshalJSON сохраняет omission/null/value при persistence команды.
func (m WorkMutation) MarshalJSON() ([]byte, error) {
	type head struct {
		RowKey               string              `json:"row_key"`
		Action               string              `json:"action"`
		Intent               string              `json:"intent"`
		WorkID               *PassportID         `json:"work_id,omitempty"`
		ExpectedRevision     PassportRevision    `json:"expected_revision"`
		WellID               PassportID          `json:"well_id"`
		ExpectedWellRevision PassportRevision    `json:"expected_well_revision"`
		SourceNamespace      string              `json:"source_namespace"`
		SourceRecordKey      string              `json:"source_record_key"`
		Equipment            *WorkEquipmentPatch `json:"equipment,omitempty"`
		Replacement          *PassportMutation   `json:"replacement,omitempty"`
		Reason               string              `json:"reason"`
		Kind                 *json.RawMessage    `json:"kind,omitempty"`
		StartedOn            *json.RawMessage    `json:"started_on,omitempty"`
		CompletedOn          *json.RawMessage    `json:"completed_on,omitempty"`
		DurationHours        *json.RawMessage    `json:"duration_hours,omitempty"`
		Description          *json.RawMessage    `json:"description,omitempty"`
		Result               *json.RawMessage    `json:"result,omitempty"`
		Performer            *json.RawMessage    `json:"performer,omitempty"`
		SourceReference      *json.RawMessage    `json:"source_reference,omitempty"`
	}
	return json.Marshal(head{m.RowKey, m.Action, m.Intent, m.WorkID, m.ExpectedRevision, m.WellID, m.ExpectedWellRevision, m.SourceNamespace, m.SourceRecordKey, m.Equipment, m.Replacement, m.Reason, passportFieldJSON(m.Kind), passportFieldJSON(m.StartedOn), passportFieldJSON(m.CompletedOn), passportFieldJSON(m.DurationHours), passportFieldJSON(m.Description), passportFieldJSON(m.Result), passportFieldJSON(m.Performer), passportFieldJSON(m.SourceReference)})
}

type WorkChangeSet struct {
	SchemaVersion string         `json:"schema_version"`
	Rows          []WorkMutation `json:"rows"`
}
type WorkBasis struct {
	Events    []PassportEvent
	Records   []WorkRecord
	Passports []PassportBasis
}
type WorkDiff struct {
	RowKey string      `json:"row_key"`
	Before *WorkRecord `json:"before"`
	After  WorkRecord  `json:"after"`
}
type WorkPrepared struct {
	ChangeSet      WorkChangeSet    `json:"change_set"`
	Diff           []WorkDiff       `json:"work_diff"`
	Passport       PassportPrepared `json:"passport"`
	Issues         []PassportIssue  `json:"issues"`
	ChangedCount   int              `json:"changed_count"`
	UnchangedCount int              `json:"unchanged_count"`
	Unchanged      []WorkRecord     `json:"-"`
}
type WorkPreview struct {
	ID             PassportID       `json:"id"`
	Digest         string           `json:"digest"`
	ExpiresAt      time.Time        `json:"expires_at"`
	Commands       WorkChangeSet    `json:"commands"`
	WorkDiff       []WorkDiff       `json:"work_diff"`
	PassportDiff   []PassportDiff   `json:"passport_diff"`
	Issues         []PassportIssue  `json:"issues"`
	ChangedCount   int              `json:"changed_count"`
	UnchangedCount int              `json:"unchanged_count"`
	Generation     PassportRevision `json:"generation"`
}
type WorkReceiptRow struct {
	RowKey            string     `json:"row_key"`
	Work              WorkRecord `json:"work"`
	PassportPreserved bool       `json:"passport_preserved"`
}
type WorkReceipt struct {
	ID             PassportID       `json:"id"`
	RequestID      string           `json:"request_id"`
	RecordedAt     time.Time        `json:"recorded_at"`
	Actor          PassportActor    `json:"actor"`
	InputChannel   PassportSource   `json:"input_channel"`
	ChangedCount   int              `json:"changed_count"`
	UnchangedCount int              `json:"unchanged_count"`
	Rows           []WorkReceiptRow `json:"rows"`
	Passport       *PassportReceipt `json:"passport,omitempty"`
}
type WorkEvent struct {
	ID         PassportID         `json:"id"`
	WorkID     PassportID         `json:"work_id"`
	Revision   PassportRevision   `json:"revision"`
	RecordedAt time.Time          `json:"recorded_at"`
	Actor      PassportActor      `json:"actor"`
	Reason     string             `json:"reason"`
	Action     string             `json:"action"`
	Before     *WorkRecord        `json:"before"`
	After      WorkRecord         `json:"after"`
	ReceiptID  PassportID         `json:"receipt_id,omitempty"`
	Provenance PassportProvenance `json:"provenance"`
}
type WorkCapabilities struct {
	Mode         string           `json:"mode"`
	Generation   PassportRevision `json:"generation"`
	ActivationID *string          `json:"activation_id"`
	ActivatedAt  *time.Time       `json:"activated_at"`
}
type WorkPolicy = PassportPolicy
type WorkCommitRequest = PassportCommitInput
type WorkWorkbook struct {
	ChangeSet  WorkChangeSet
	FileSHA256 string
	Rows       []PassportRowSource
	Mode       string
}
type WorkExportRequest struct {
	WellIDs []PassportID `json:"well_ids"`
	Mode    string       `json:"mode"`
	Query   TableQuery   `json:"query"`
}
type WorkExport struct {
	Mode       string
	Template   bool
	ExportedAt time.Time
	Wells      []PassportView
	Records    []WorkRecord
	History    []WorkEvent
}

// WorkPreviewRetiredError раскрывает recovery ID только после current receipt authority/scope checks.
type WorkPreviewRetiredError struct {
	ReceiptID PassportID
	Err       error
}

func (e *WorkPreviewRetiredError) Error() string { return e.Err.Error() }
func (e *WorkPreviewRetiredError) Unwrap() error { return e.Err }
