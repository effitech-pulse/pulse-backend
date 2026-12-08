package integration

import (
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestTelemetryObservationLabelCorrectionAndWithdrawal(t *testing.T) {
	p, s, ctx, _, well, c, _ := deviationFixture(t)
	from := c.GraphFrom.AddDate(-1, 0, 0).Truncate(time.Microsecond)
	to := c.GraphTo.AddDate(-1, 0, 0).Truncate(time.Microsecond)
	in := domain.TelemetryObservationCreate{RequestID: uaReq(89001), WellID: well, SourceID: "obs", Channels: []string{"Ped_load"}, From: from, To: to, Label: "deposits_clogging", Confidence: "tentative"}

	first, err := s.CreateObservation(ctx, in)
	if err != nil {
		t.Fatalf("labelled observation without comment: %v", err)
	}
	if first.Label != "deposits_clogging" || first.Confidence != "tentative" || first.Comment != "" || first.SupersededBy != 0 || first.WithdrawnAt != nil {
		t.Fatalf("created: %+v", first)
	}

	fix := in
	fix.RequestID, fix.Label, fix.Confidence, fix.SupersedesID = uaReq(89002), "normal", "sure", first.ID
	second, err := s.CreateObservation(ctx, fix)
	if err != nil {
		t.Fatalf("correction: %v", err)
	}
	if replay, err := s.CreateObservation(ctx, fix); err != nil || replay.ID != second.ID {
		t.Fatalf("correction replay: %+v %v", replay, err)
	}
	stale := fix
	stale.RequestID = uaReq(89003)
	if _, err = s.CreateObservation(ctx, stale); err == nil {
		t.Fatal("second correction of the same record accepted")
	}

	page, err := s.Observations(ctx, well, 0, "obs", true)
	if err != nil || len(page.Items) != 2 || page.FormatVersion != 2 || page.Confirmation != "unconfirmed" {
		t.Fatalf("export keeps history: %+v %v", page, err)
	}
	if old := page.Items[1]; old.ID != first.ID || old.SupersededBy != second.ID || old.Label != "deposits_clogging" {
		t.Fatalf("original must stay unchanged: %+v", old)
	}

	outside := domain.ObservationPeriod{From: to, To: to.Add(time.Hour)}
	if page, err = s.Observations(ctx, well, 0, "obs", false, outside); err != nil || len(page.Items) != 0 {
		t.Fatalf("half-open period filter: %+v %v", page, err)
	}

	if _, err = s.WithdrawObservation(ctx, first.ID); err == nil {
		t.Fatal("withdrew a superseded record")
	}
	gone, err := s.WithdrawObservation(ctx, second.ID)
	if err != nil || gone.WithdrawnAt == nil {
		t.Fatalf("withdraw: %+v %v", gone, err)
	}
	again, err := s.WithdrawObservation(ctx, second.ID)
	if err != nil || again.WithdrawnAt == nil || !again.WithdrawnAt.Equal(*gone.WithdrawnAt) {
		t.Fatalf("withdraw replay: %+v %v", again, err)
	}
	late := fix
	late.RequestID, late.SupersedesID = uaReq(89004), second.ID
	if _, err = s.CreateObservation(ctx, late); err == nil {
		t.Fatal("correction of a withdrawn record accepted")
	}

	// Чужую запись нельзя ни исправить, ни отозвать.
	own := in
	own.RequestID = uaReq(89005)
	third, err := s.CreateObservation(ctx, own)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exec(ctx, `WITH other AS(INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES('other-author','Synthetic','unused','admin','{}')RETURNING id) UPDATE telemetry_observation SET author_id=(SELECT id FROM other) WHERE observation_id=$1`, third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.WithdrawObservation(ctx, third.ID); err == nil {
		t.Fatal("withdrew another author's record")
	}
	foreign := fix
	foreign.RequestID, foreign.SupersedesID = uaReq(89006), third.ID
	if _, err = s.CreateObservation(ctx, foreign); err == nil {
		t.Fatal("corrected another author's record")
	}

	for i, bad := range []domain.TelemetryObservationCreate{
		{Label: "failure_2", Confidence: "sure"},
		{Label: "normal"},
		{Confidence: "sure", Comment: "без метки"},
		{},
	} {
		next := in
		next.RequestID, next.Label, next.Confidence, next.Comment = uaReq(89010+i), bad.Label, bad.Confidence, bad.Comment
		if _, err = s.CreateObservation(ctx, next); err == nil {
			t.Fatalf("invalid label input %d accepted", i)
		}
	}
}
