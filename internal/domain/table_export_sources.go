package domain

import "time"

// TableExportSnapshot фиксирует текущий каталог, справочники и выбранный сохранённый результат.
type TableExportSnapshot struct {
	Alerts             []Alert
	Wells              []Well
	NGDUs, Departments []Reference
	Snapshot           *CohortSnapshot
	LatestRunID        *int64
	CapturedAt         time.Time
}
