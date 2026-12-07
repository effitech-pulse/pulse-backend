package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const standTelemetryRecipe = "stand-telemetry-v2"

// StandTelemetryDailyReader возвращает последние 90 календарных дней стенда.
type StandTelemetryDailyReader interface {
	StandTelemetryDailyFlow(context.Context, int64) (time.Time, time.Time, []domain.DailyFlowSourceRow, error)
}

func NewStandTelemetryDailyFlow(catalog *Catalog, store StandTelemetryDailyReader, writer DailyFlowWorkbookWriter) *DailyFlow {
	flow := NewDailyFlow(catalog, nil, nil, writer, "stand_telemetry")
	flow.standTelemetry = store
	return flow
}

func (s *DailyFlow) readStandTelemetry(ctx context.Context, id int64, q domain.DailyFlowQuery) (domain.DailyFlowResult, error) {
	if s.standTelemetry == nil {
		return domain.DailyFlowResult{}, dailyUnavailable()
	}
	if q.DatasetVersion != "" && q.DatasetVersion != domain.StandTelemetryDatasetVersion {
		return domain.DailyFlowResult{}, dailyChanged()
	}
	seedStart, last, actuals, err := s.standTelemetry.StandTelemetryDailyFlow(ctx, id)
	if err != nil || id < 1 || id > 300 || last.AddDate(0, 0, -89).Before(seedStart) {
		return domain.DailyFlowResult{}, dailyUnavailable()
	}
	rows := standTelemetryWithExpected(id, seedStart, last, actuals)
	profile := domain.DailyFlowProfile{
		DatasetVersion: domain.StandTelemetryDatasetVersion,
		RecipeVersion:  standTelemetryRecipe,
		StartDate:      last.AddDate(0, 0, -89).Format(time.DateOnly),
		EndDate:        last.Format(time.DateOnly),
		ManifestSHA256: domain.StandTelemetryManifestSHA256,
	}
	start, end, err := dailyInterval(q, profile)
	if err != nil {
		return domain.DailyFlowResult{}, err
	}
	snapshot, err := json.Marshal(struct {
		WellID int64
		End    string
		Rows   []domain.DailyFlowSourceRow
	}{id, profile.EndDate, rows})
	if err != nil {
		return domain.DailyFlowResult{}, dailyUnavailable()
	}
	digest := sha256.Sum256(snapshot)
	profile.DatasetSHA256 = hex.EncodeToString(digest[:])
	selected := make([]domain.DailyFlowSourceRow, 0, len(rows))
	for _, row := range rows {
		if row.Date >= start && row.Date <= end {
			selected = append(selected, row)
		}
	}
	return dailyResult(ctx, id, q, start, end, profile, "telemetry", selected)
}

// standTelemetryWithExpected повторяет нормальный режим генератора demo_year_v1.
// Проверенный манифест связывает ID Pulse 1..300 с индексами генератора 0..299.
func standTelemetryWithExpected(id int64, seedStart, last time.Time, actuals []domain.DailyFlowSourceRow) []domain.DailyFlowSourceRow {
	byDate := make(map[string]domain.DailyFlowSourceRow, len(actuals))
	for _, row := range actuals {
		byDate[row.Date] = row
	}
	const hoursInDay = 24
	const hoursInYear = 365 * hoursInDay
	base := 85 + float64((id-1)%17)*3
	rows := make([]domain.DailyFlowSourceRow, 0, 90)
	for day := last.AddDate(0, 0, -89); !day.After(last); day = day.AddDate(0, 0, 1) {
		firstHour := int(day.Sub(seedStart) / time.Hour)
		var total float64
		for hour := firstHour; hour < firstHour+hoursInDay; hour++ {
			total += base + 4*math.Sin(float64(hour)*2*math.Pi/hoursInYear)
		}
		expected := int64(math.Round(total / hoursInDay * 100))
		date := day.Format(time.DateOnly)
		row := byDate[date]
		row.Date = date
		row.RecordState = "present"
		row.ExpectedHundredths = &expected
		rows = append(rows, row)
	}
	return rows
}
