package domain

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// OperatingReferenceID — ключ справочника НГДУ/цехов: допустимы ноль и
// отрицательные локальные ключи. Идентификаторы скважин остаются PassportID.
type OperatingReferenceID int64

func (id OperatingReferenceID) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatInt(int64(id), 10))
}

func (id *OperatingReferenceID) UnmarshalJSON(raw []byte) error {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("operating reference must be a decimal string: %w", err)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != value {
		return fmt.Errorf("invalid operating reference integer")
	}
	*id = OperatingReferenceID(n)
	return nil
}
