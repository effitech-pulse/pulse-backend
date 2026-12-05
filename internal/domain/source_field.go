package domain

import (
	"encoding/json"
	"slices"
	"strings"
)

// SourceFieldOptions задаёт независимые разрешения представления. nil у старого
// mapping сохраняет числовую семантику и не публикует поле автоматически.
type SourceFieldOptions struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Purpose       string `json:"purpose"`
	ColumnEnabled bool   `json:"column_enabled"`
	FilterEnabled bool   `json:"filter_enabled"`
	SortEnabled   bool   `json:"sort_enabled"`
}
type SourceFieldDefinition struct {
	FieldID       string   `json:"field_id"`
	SourceID      string   `json:"source_id"`
	Key           string   `json:"key"`
	Entity        string   `json:"entity"`
	Binding       string   `json:"binding"`
	EntityKey     string   `json:"entity_key"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Unit          string   `json:"unit"`
	Purpose       string   `json:"purpose"`
	ColumnEnabled bool     `json:"column_enabled"`
	FilterEnabled bool     `json:"filter_enabled"`
	SortEnabled   bool     `json:"sort_enabled"`
	Operators     []string `json:"operators"`
	Revision      int      `json:"revision"`
}
type SourceFieldEdit struct {
	Key string `json:"key"`
	SourceFieldOptions
}
type SourceFieldsUpdate struct {
	ExpectedRevision int               `json:"expected_revision"`
	Fields           []SourceFieldEdit `json:"fields"`
}
type SourceFieldCatalog struct {
	SourceID string                  `json:"source_id"`
	Revision int                     `json:"revision"`
	Fields   []SourceFieldDefinition `json:"fields"`
}
type SourceAttributeValue struct {
	Type  string
	Value json.RawMessage
}

func SourceFieldOperators(kind string) []string {
	switch kind {
	case "number":
		return []string{"range", "in", "gt", "lt"}
	case "datetime":
		return []string{"range", "in"}
	case "string":
		return []string{"contains", "in"}
	case "boolean":
		return []string{"in"}
	default:
		return []string{}
	}
}
func SourceMappingOptions(m Mapping) SourceFieldOptions {
	if m.ReportField != nil {
		return *m.ReportField
	}
	purpose := "measurement"
	if m.IsSet || strings.HasPrefix(m.Parameter, "set_") {
		purpose = "setpoint"
	}
	return SourceFieldOptions{Name: m.Parameter, Type: "number", Purpose: purpose}
}
func SourceFields(source TelemetrySource) []SourceFieldDefinition {
	out := make([]SourceFieldDefinition, 0, len(source.Mappings))
	binding := source.WellIdentity
	if binding == "" {
		binding = "legacy"
	}
	for _, mapping := range source.Mappings {
		options := SourceMappingOptions(mapping)
		out = append(out, SourceFieldDefinition{FieldID: source.ID + ":" + mapping.Parameter, SourceID: source.ID, Key: mapping.Parameter, Entity: "well", Binding: binding, EntityKey: source.WellField, Name: options.Name, Type: options.Type, Unit: mapping.Unit, Purpose: options.Purpose, ColumnEnabled: options.ColumnEnabled, FilterEnabled: options.FilterEnabled, SortEnabled: options.SortEnabled, Operators: SourceFieldOperators(options.Type), Revision: source.ProfileVersion})
	}
	return out
}
func ValidateSourceFieldMapping(m Mapping) error {
	if m.ReportField == nil {
		return nil
	}
	o := *m.ReportField
	if len(m.Parameter) > 160 || !UATaskText(m.Parameter, 1, 160) || !UATaskText(strings.TrimSpace(o.Name), 1, 200) || !slices.Contains([]string{"number", "string", "boolean", "datetime"}, o.Type) || !slices.Contains([]string{"measurement", "setpoint", "attribute"}, o.Purpose) || (o.Purpose != "attribute" && o.Type != "number") || (strings.HasPrefix(m.Parameter, "set_") && o.Purpose == "measurement") || (o.Type != "number" && (m.Unit != "" || (m.Scale != 0 && m.Scale != 1) || m.Offset != 0)) {
		return NewError(Invalid, "invalid_source_field")
	}
	return nil
}

// MergeSourceFieldMetadata не позволяет старому клиенту, не знающему report_field,
// стереть настройки словаря при обычном редактировании источника.
func MergeSourceFieldMetadata(old, next TelemetrySource) TelemetrySource {
	byKey := map[string]Mapping{}
	for _, mapping := range old.Mappings {
		byKey[mapping.Parameter] = mapping
	}
	next.Mappings = append([]Mapping(nil), next.Mappings...)
	for i := range next.Mappings {
		mapping := &next.Mappings[i]
		if mapping.ReportField == nil {
			if previous, ok := byKey[mapping.Parameter]; ok {
				if previous.ReportField != nil {
					o := *previous.ReportField
					mapping.ReportField = &o
				} else if previous.IsSet {
					mapping.IsSet = true
				}
			}
		}
		if mapping.ReportField != nil {
			o := *mapping.ReportField
			o.Name = strings.TrimSpace(o.Name)
			mapping.ReportField = &o
			mapping.IsSet = o.Purpose == "setpoint"
		}
	}
	return next
}
func ApplySourceFields(source TelemetrySource, in SourceFieldsUpdate) (TelemetrySource, error) {
	if in.ExpectedRevision < 0 || len(in.Fields) != len(source.Mappings) {
		return source, NewError(Invalid, "invalid_source_fields")
	}
	byKey := map[string]SourceFieldOptions{}
	for _, edit := range in.Fields {
		if _, ok := byKey[edit.Key]; ok {
			return source, NewError(Invalid, "invalid_source_fields")
		}
		byKey[edit.Key] = edit.SourceFieldOptions
	}
	source.Mappings = append([]Mapping(nil), source.Mappings...)
	for i := range source.Mappings {
		options, ok := byKey[source.Mappings[i].Parameter]
		if !ok {
			return source, NewError(Invalid, "invalid_source_fields")
		}
		options.Name = strings.TrimSpace(options.Name)
		source.Mappings[i].ReportField = &options
		source.Mappings[i].IsSet = options.Purpose == "setpoint"
		if err := ValidateSourceFieldMapping(source.Mappings[i]); err != nil {
			return source, err
		}
	}
	return source, nil
}

// SourceFieldHistoryCompatible исключает переинтерпретацию сохранённого значения
// или привязки скважины. Display name и флаги не меняют физический смысл истории.
func SourceFieldHistoryCompatible(current, profile TelemetrySource, key string) bool {
	if current.WellIdentity != profile.WellIdentity || current.WellField != profile.WellField || current.TimeField != profile.TimeField {
		return false
	}
	var a, b *Mapping
	for i := range current.Mappings {
		if current.Mappings[i].Parameter == key {
			a = &current.Mappings[i]
			break
		}
	}
	for i := range profile.Mappings {
		if profile.Mappings[i].Parameter == key {
			b = &profile.Mappings[i]
			break
		}
	}
	if a == nil || b == nil {
		return false
	}
	ao, bo := SourceMappingOptions(*a), SourceMappingOptions(*b)
	return a.Field == b.Field && a.Parameter == b.Parameter && a.Unit == b.Unit && a.Scale == b.Scale && a.Offset == b.Offset && a.Missing == b.Missing && ao.Type == bo.Type && ao.Purpose == bo.Purpose
}
