package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// StandSeedConfig — публичный рецепт без паролей и DSN.
type StandSeedConfig struct {
	SchemaVersion  int                `json:"schema_version"`
	DatasetVersion string             `json:"dataset_version"`
	Seed           int64              `json:"seed"`
	T0             time.Time          `json:"t0"`
	PhysicalRecipe string             `json:"physical_recipe"`
	Endpoints      StandSeedEndpoints `json:"endpoints"`
	Limits         StandSeedLimits    `json:"limits"`
}
type StandSeedEndpoints struct {
	Backend string `json:"backend"`
	Data    string `json:"data"`
}
type StandSeedLimits struct {
	PageRows         int   `json:"page_rows"`
	ResponseBytes    int64 `json:"response_bytes"`
	TransactionRows  int   `json:"transaction_rows"`
	MaxRows          int64 `json:"max_rows"`
	MaxRelationBytes int64 `json:"max_relation_bytes"`
	MemoryBytes      int64 `json:"memory_bytes"`
	MaxCycles        int   `json:"max_cycles"`
	DeadlineSeconds  int   `json:"deadline_seconds"`
}
type StandSeedOrganization struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}
type StandSeedDepartment struct {
	Key     string `json:"key"`
	NGDUKey string `json:"ngdu_key"`
	Name    string `json:"name"`
}
type StandSeedMember struct {
	Ordinal       int    `json:"ordinal"`
	Number        string `json:"number"`
	UnitekID      int64  `json:"unitek_id"`
	ArmitsID      int64  `json:"armits_id"`
	NGDUKey       string `json:"ngdu_key"`
	DepartmentKey string `json:"department_key"`
}
type StandSeedPersona struct {
	Login         string `json:"login"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	JobTitle      string `json:"job_title"`
	NGDUKey       string `json:"ngdu_key"`
	DepartmentKey string `json:"department_key"`
	ManagerLogin  string `json:"manager_login"`
}
type StandSeedCounts struct {
	OwnedWells    int `json:"owned_wells"`
	Organizations int `json:"organizations"`
	Departments   int `json:"departments"`
	Accounts      int `json:"accounts"`
	Channels      int `json:"channels"`
}

type StandSeedPlan struct {
	Counts              StandSeedCounts         `json:"counts"`
	Config              StandSeedConfig         `json:"config"`
	Epoch               time.Time               `json:"epoch"`
	Organizations       []StandSeedOrganization `json:"organizations"`
	Departments         []StandSeedDepartment   `json:"departments"`
	Members             []StandSeedMember       `json:"members"`
	Personas            []StandSeedPersona      `json:"personas"`
	Channels            []string                `json:"channels"`
	MaximumMeasurements int64                   `json:"maximum_measurements"`
	Fingerprint         string                  `json:"fingerprint"`
}

// StandSeedLock связывает утверждённый target с фактическими runtime identities.
type StandSeedLock struct {
	SchemaVersion        int    `json:"schema_version"`
	TargetID             string `json:"target_id"`
	DatabaseIdentity     string `json:"database_identity"`
	Schema               string `json:"schema"`
	SchemaVersionDB      int    `json:"schema_version_db"`
	RuntimeSHA256        string `json:"runtime_sha256"`
	SourceSHA256         string `json:"source_sha256"`
	ConfigSHA256         string `json:"config_sha256"`
	CapabilitiesSHA256   string `json:"capabilities_sha256"`
	ModelSHA256          string `json:"model_sha256"`
	CohortSHA256         string `json:"cohort_sha256"`
	SourceProfilesSHA256 string `json:"source_profiles_sha256"`
}
type StandSeedPreflight struct {
	Lock     StandSeedLock `json:"lock"`
	Verified bool          `json:"verified"`
}
type StandSeedReport struct {
	Fingerprint string `json:"fingerprint"`
	Mode        string `json:"mode"`
	Phase       string `json:"phase"`
	Status      string `json:"status"`
	Completed   bool   `json:"completed"`
}

// StandSeedRequest сохраняет исходный request и ожидаемую revision при неизвестном результате.
type StandSeedRequest struct {
	RequestID        string          `json:"request_id"`
	ExpectedRevision int64           `json:"expected_revision"`
	Body             json.RawMessage `json:"body"`
}
type StandSeedObject struct {
	Kind             string `json:"kind"`
	Key              string `json:"key"`
	ObjectID         int64  `json:"object_id"`
	OriginalSHA256   string `json:"original_sha256"`
	OriginalRevision int64  `json:"original_revision"`
}
type StandSeedReceipt struct {
	ReceiptID string            `json:"receipt_id"`
	Objects   []StandSeedObject `json:"objects"`
	Payload   json.RawMessage   `json:"payload"`
}
type StandSeedOperation struct {
	TargetID   string
	Key        string
	Request    StandSeedRequest
	Commitment string
	State      string
	Receipt    *StandSeedReceipt
}
type StandSeedContextCapture struct {
	ActiveVersion string  `json:"active_version"`
	SourceVersion string  `json:"source_version"`
	ActiveSHA256  string  `json:"active_sha256"`
	SourceSHA256  string  `json:"source_sha256"`
	ActorIDs      []int64 `json:"actor_ids"`
}

// StandSeedRequestCommitment канонизирует JSON без потери int64 precision.
func StandSeedRequestCommitment(request StandSeedRequest) (string, error) {
	raw, e := json.Marshal(request)
	if e != nil {
		return "", e
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value any
	if e = d.Decode(&value); e != nil {
		return "", e
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return "", fmt.Errorf("invalid request JSON")
	}
	raw, e = json.Marshal(value)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}
