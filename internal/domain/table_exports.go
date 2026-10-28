package domain

import "time"

// ExportKind задаёт тип экспортируемой ячейки, независимо от оформления UI.
type ExportKind string
type ExportFormat string

const (
	MaxTableExportRows      = 50000
	MaxTableExportColumns   = 64
	MaxTableExportBytes     = 20 << 20
	MaxTableExportPayload   = 64 << 20
	MaxTableExportCellUnits = 32767
)

type ExportColumn struct {
	Key, Header string
	Kind        ExportKind
}

// ExportCell отличает пропуск от нуля, false и пустой строки.
type ExportCell struct {
	Text    *string
	Number  *float64
	Boolean *bool
}
type ExportRow []ExportCell
type ExportMetadata struct {
	ReportKey, View string
	SchemaVersion   int
	GeneratedAt     time.Time
	RunID           *int64
	AsOf            *time.Time
	MLCapturedAt    *time.Time
	PGCapturedAt    *time.Time
	GraphRevision   *int64
	Query           TableQuery
	Context         TableExportContext
}
type ExportDocument struct {
	Columns  []ExportColumn
	Rows     []ExportRow
	Metadata ExportMetadata
}

// TableExportContext содержит только разрешённые предметные параметры отчётов.
type TableExportContext struct {
	WellID, RecordID, RunID, GraphRevision *int64
	Archive                                string
	Start, End                             *time.Time
	Channels                               []string
}
type TableExportRequest struct {
	ReportKey, View string
	SchemaVersion   int
	Format          ExportFormat
	Query           TableQuery
	Columns         []string
	Context         TableExportContext
}
type TableExportSelection struct {
	ReportKey, View string
	SchemaVersion   int
	Query           TableQuery
	ColumnKeys      []string
	Context         TableExportContext
	Limit           int
}
type TableExportFile struct {
	Body           []byte
	MIME, Filename string
	Empty          bool
}

// ExportLimitError позволяет HTTP-слою сообщить 413 до передачи части файла.
type ExportLimitError struct{ Reason string }

func (e *ExportLimitError) Error() string { return "table_export_limit_exceeded" }
