package domain

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var operatingUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func NormalizeOperatingCommand(c OperatingCommand) (OperatingCommand, error) {
	c.Reason = strings.TrimSpace(c.Reason)
	if !operatingUUID.MatchString(c.RequestID) || !utf8.ValidString(c.Reason) || len(c.Reason) > 8000 || utf8.RuneCountInString(c.Reason) < 1 || utf8.RuneCountInString(c.Reason) > 2000 {
		return c, OperatingError(Invalid, "validation_error")
	}
	for _, r := range c.Reason {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return c, OperatingError(Invalid, "validation_error")
		}
	}
	return c, nil
}

// OperatingCommandData.MarshalJSON сохраняет omission/null/value в digest намерения.
func (d OperatingCommandData) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		State   *json.RawMessage `json:"state,omitempty"`
		From    *json.RawMessage `json:"effective_from,omitempty"`
		To      *json.RawMessage `json:"effective_to,omitempty"`
		At      *json.RawMessage `json:"effective_at,omitempty"`
		Ref     *json.RawMessage `json:"work_ref,omitempty"`
		Confirm *json.RawMessage `json:"confirm_continuing,omitempty"`
	}{operatingFieldJSON(d.State), operatingFieldJSON(d.EffectiveFrom), operatingFieldJSON(d.EffectiveTo), operatingFieldJSON(d.EffectiveAt), operatingFieldJSON(d.WorkRef), operatingFieldJSON(d.ConfirmContinuing)})
}

// PrepareOperatingCommand вычисляет atomic before/after без присвоения новых database IDs.
func PrepareOperatingCommand(well PassportID, c OperatingCommand, intervals []OperatingInterval, now OperatingTime) ([]OperatingChange, error) {
	out := []OperatingChange{}
	invalid := func() ([]OperatingChange, error) { return nil, OperatingError(Invalid, "validation_error") }
	var e error
	c, e = NormalizeOperatingCommand(c)
	if e != nil {
		return nil, e
	}
	if well <= 0 || c.ExpectedTimelineRevision < 0 {
		return invalid()
	}
	d := c.Data
	targetRequired := slices.Contains([]string{"close", "correct", "void"}, c.Action)
	if targetRequired != (c.IntervalID != nil) || targetRequired != (c.ExpectedIntervalRevision != nil) || c.IntervalID != nil && *c.IntervalID <= 0 || c.ExpectedIntervalRevision != nil && *c.ExpectedIntervalRevision <= 0 {
		return invalid()
	}
	var old *OperatingInterval
	var open *OperatingInterval
	for _, i := range intervals {
		if i.Validity != "recorded" {
			continue
		}
		v := i
		if c.IntervalID != nil && i.ID == *c.IntervalID {
			old = &v
		}
		if i.EffectiveTo == nil {
			if open != nil {
				return nil, OperatingError(Unavailable, "report_unavailable")
			}
			open = &v
		}
	}
	if targetRequired {
		if old == nil {
			return nil, OperatingError(Duplicate, "interval_not_current")
		}
		if old.Revision != *c.ExpectedIntervalRevision {
			return nil, OperatingError(Duplicate, "revision_conflict")
		}
	}
	var next OperatingInterval
	if old != nil {
		next = *old
		next.Revision++
	} else {
		next = OperatingInterval{WellID: well, Revision: 1, Validity: "recorded", Source: "manual", RecordedAt: now}
		var ref *PassportID
		next.WorkRef = &ref
	}
	next.Reason = c.Reason
	next.LastConfirmedAt = now
	forbidden := func(state, from, to, at, ref, confirm bool) bool {
		return !state && d.State.Present || !from && d.EffectiveFrom.Present || !to && d.EffectiveTo.Present || !at && d.EffectiveAt.Present || !ref && d.WorkRef.Present || !confirm && d.ConfirmContinuing.Present
	}
	applyContent := func() {
		if d.State.Present {
			next.State = d.State.Value
		}
		if d.EffectiveFrom.Present {
			next.EffectiveFrom = d.EffectiveFrom.Value
		}
		if d.EffectiveTo.Present {
			next.EffectiveTo = nil
			if !d.EffectiveTo.Null {
				v := d.EffectiveTo.Value
				next.EffectiveTo = &v
			}
		}
		if d.WorkRef.Present {
			var ref *PassportID
			if !d.WorkRef.Null {
				v := d.WorkRef.Value
				ref = &v
			}
			next.WorkRef = &ref
		}
	}
	switch c.Action {
	case "create":
		if forbidden(true, true, true, false, true, true) || !d.State.Present || !d.EffectiveFrom.Present || !d.EffectiveTo.Present {
			return invalid()
		}
		applyContent()
	case "correct":
		if forbidden(true, true, true, false, true, true) || !d.State.Present && !d.EffectiveFrom.Present && !d.EffectiveTo.Present && !d.WorkRef.Present {
			return invalid()
		}
		applyContent()
	case "transition":
		if forbidden(true, false, false, true, true, true) || !d.State.Present || !d.EffectiveAt.Present || d.EffectiveAt.Null || !d.ConfirmContinuing.Present || !d.ConfirmContinuing.Value {
			return invalid()
		}
		next.State = d.State.Value
		next.EffectiveFrom = d.EffectiveAt.Value
		applyContent()
		if open != nil {
			if !d.EffectiveAt.Value.After(open.EffectiveFrom.Time) {
				return invalid()
			}
			closed := *open
			closed.Revision++
			at := d.EffectiveAt.Value
			closed.EffectiveTo = &at
			closed.LastConfirmedAt = now
			closed.Reason = c.Reason
			out = append(out, OperatingChange{Before: open, After: closed})
		}
	case "close":
		if forbidden(false, false, false, true, false, false) || !d.EffectiveAt.Present || d.EffectiveAt.Null {
			return invalid()
		}
		if old.EffectiveTo != nil {
			return nil, OperatingError(Duplicate, "interval_not_current")
		}
		v := d.EffectiveAt.Value
		next.EffectiveTo = &v
	case "void":
		if forbidden(false, false, false, false, false, false) {
			return invalid()
		}
		next.Validity = "voided"
	default:
		return invalid()
	}
	if d.State.Null || d.EffectiveFrom.Null || d.WorkRef.Present && !d.WorkRef.Null && d.WorkRef.Value <= 0 || d.ConfirmContinuing.Null || d.State.Present && !operatingValidState(d.State.Value) {
		return invalid()
	}
	if next.Validity == "recorded" {
		if !operatingValidState(next.State) || next.EffectiveFrom.IsZero() || next.EffectiveFrom.After(now.Time) || next.EffectiveTo != nil && (!next.EffectiveFrom.Before(next.EffectiveTo.Time) || next.EffectiveTo.After(now.Time)) {
			return invalid()
		}
		if next.EffectiveTo == nil && (!d.ConfirmContinuing.Present || !d.ConfirmContinuing.Value) {
			return invalid()
		}
		for _, i := range intervals {
			if i.Validity != "recorded" || old != nil && i.ID == old.ID || c.Action == "transition" && open != nil && i.ID == open.ID {
				continue
			}
			if (next.EffectiveTo == nil || i.EffectiveFrom.Before(next.EffectiveTo.Time)) && (i.EffectiveTo == nil || next.EffectiveFrom.Before(i.EffectiveTo.Time)) {
				return nil, OperatingError(Duplicate, "interval_overlap")
			}
		}
	}
	out = append(out, OperatingChange{Before: old, After: next})
	return out, nil
}

func operatingFieldJSON[T any](f Field[T]) *json.RawMessage {
	if !f.Present {
		return nil
	}
	raw := json.RawMessage("null")
	if !f.Null {
		b, _ := json.Marshal(f.Value)
		raw = b
	}
	return &raw
}

// OperatingCurrentAssertion не выбирает победителя при повреждённых пересекающихся фактах.
// Вход — recorded intervals одной well, содержащие один и тот же server cutoff.
func OperatingCurrentAssertion(intervals []OperatingInterval, allowed bool) (*OperatingInterval, error) {
	if len(intervals) > 1 {
		return nil, OperatingError(Unavailable, "report_unavailable")
	}
	if len(intervals) == 0 {
		return nil, nil
	}
	current := RedactOperatingInterval(intervals[0], allowed)
	return &current, nil
}
