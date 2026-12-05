package domain

import "testing"

func TestSourceFieldsLegacyAndIndependentPermissions(t *testing.T) {
	source := TelemetrySource{ID: "irz", ProfileVersion: 3, WellIdentity: "pulse", WellField: "well", Mappings: []Mapping{{Parameter: "load", Unit: "%"}, {Parameter: "set_limit", IsSet: true, Unit: "%", ReportField: &SourceFieldOptions{Name: "Уставка", Type: "number", Purpose: "setpoint", FilterEnabled: true, SortEnabled: true}}}}
	fields := SourceFields(source)
	if len(fields) != 2 || fields[0].FieldID != "irz:load" || fields[0].ColumnEnabled || fields[0].FilterEnabled || fields[0].Purpose != "measurement" {
		t.Fatal(fields)
	}
	if fields[1].ColumnEnabled || !fields[1].FilterEnabled || !fields[1].SortEnabled || fields[1].Revision != 3 {
		t.Fatal(fields[1])
	}
	if fields[1].Entity != "well" || fields[1].Binding != "pulse" || fields[1].EntityKey != "well" {
		t.Fatal(fields[1])
	}
}
func TestSourceFieldValidationAndMetadataMerge(t *testing.T) {
	old := TelemetrySource{Mappings: []Mapping{{Parameter: "status", Scale: 1, ReportField: &SourceFieldOptions{Name: "Состояние", Type: "boolean", Purpose: "attribute", ColumnEnabled: true}}}}
	next := MergeSourceFieldMetadata(old, TelemetrySource{Mappings: []Mapping{{Parameter: "status", Scale: 1}}})
	if next.Mappings[0].ReportField == nil || next.Mappings[0].ReportField.Type != "boolean" || !next.Mappings[0].ReportField.ColumnEnabled {
		t.Fatal(next)
	}
	next.Mappings[0].ReportField.ColumnEnabled = false
	if !old.Mappings[0].ReportField.ColumnEnabled {
		t.Fatal("metadata alias mutated old profile")
	}
	for _, kind := range []string{"string", "boolean", "datetime"} {
		if err := ValidateSourceFieldMapping(Mapping{Parameter: "value", ReportField: &SourceFieldOptions{Name: "Поле", Type: kind, Purpose: "measurement"}}); err == nil {
			t.Fatal("non-numeric measurement accepted", kind)
		}
	}
	if err := ValidateSourceFieldMapping(Mapping{Parameter: "value", Scale: 1, ReportField: &SourceFieldOptions{Name: "Поле", Type: "boolean", Purpose: "attribute"}}); err != nil {
		t.Fatal(err)
	}
}

func TestControlModeCanBeAttributeButNeverMeasurement(t *testing.T) {
	mapping := Mapping{Parameter: "set_Protection_mode", Scale: 1, ReportField: &SourceFieldOptions{Name: "Режим защиты", Type: "string", Purpose: "attribute"}}
	if e := ValidateSourceFieldMapping(mapping); e != nil {
		t.Fatal(e)
	}
	mapping.ReportField.Type = "number"
	mapping.ReportField.Purpose = "measurement"
	if e := ValidateSourceFieldMapping(mapping); e == nil {
		t.Fatal("setpoint-like control became a measurement")
	}
}
