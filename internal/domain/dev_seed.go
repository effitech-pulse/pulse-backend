package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const DevDatasetVersion = "dev100-v1"
const DevRecipeVersion = "dev-manual-v2"

type DevSeedOptions struct {
	Seed int64  `json:"seed"`
	Days int    `json:"days"`
	AsOf string `json:"as_of"`
}

func DefaultDevSeedOptions() DevSeedOptions {
	return DevSeedOptions{Seed: 20261026, Days: 90, AsOf: "2026-10-26T00:00:00Z"}
}

type DevMember struct {
	WellID     int64  `json:"well_id"`
	UnitekID   int64  `json:"unitek_id"`
	ArmitsID   int64  `json:"armits_id"`
	NGDU       int64  `json:"ngdu"`
	Department int64  `json:"department"`
	Number     string `json:"number"`
	Ordinal    int    `json:"ordinal"`
}
type DevPersona struct {
	Login       string       `json:"login"`
	Role        string       `json:"role"`
	Name        string       `json:"name"`
	Manager     string       `json:"manager"`
	NGDU        int64        `json:"ngdu"`
	Department  int64        `json:"department"`
	Funds       []string     `json:"funds"`
	Permissions []Permission `json:"permissions"`
}
type DevSeedPlan struct {
	DatasetVersion      string         `json:"dataset_version"`
	RecipeVersion       string         `json:"recipe_version"`
	Options             DevSeedOptions `json:"options"`
	Members             []DevMember    `json:"members"`
	Personas            []DevPersona   `json:"personas"`
	Channels            []string       `json:"channels"`
	Start, AsOf         time.Time
	MaximumMeasurements int    `json:"maximum_measurements"`
	Fingerprint         string `json:"fingerprint"`
	CohortHash          string `json:"cohort_hash"`
}
type DevCredential struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}
type DevMeasurement struct {
	At     time.Time
	Values map[string]*float64
}
type DevSeedResult struct {
	NoOp             bool   `json:"no_op"`
	State            string `json:"state"`
	Phase            string `json:"phase"`
	Measurements     int64  `json:"measurements"`
	DatasetID        string `json:"dataset_id"`
	TargetID         string `json:"target_id"`
	ScientificStatus string `json:"scientific_status"`
}
type DevSeedOperation struct {
	Key, Kind, RequestID, State string
	PreviewID                   int64
	Digest                      string
	Receipt                     []byte
}

// ValidateDevSeedPlan проверяет границы доверенного recipe на storage seam.
func ValidateDevSeedPlan(p DevSeedPlan) error {
	if p.DatasetVersion != DevDatasetVersion || p.RecipeVersion != DevRecipeVersion || len(p.Members) != 100 || len(p.Personas) != 10 || len(p.Channels) != 13 || p.Options.Days != 90 || p.MaximumMeasurements != 216000 {
		return fmt.Errorf("noncanonical dev recipe")
	}
	for i, m := range p.Members {
		org := i / 50
		dept := (i % 50) / 17
		if dept > 2 {
			dept = 2
		}
		if m.WellID != int64(2001+i) || m.UnitekID != int64(-910000-i) || m.ArmitsID != m.UnitekID || m.NGDU != int64(9101+org) || m.Department != int64(9111+org*10+dept) || m.Ordinal != i {
			return fmt.Errorf("invalid dev binding")
		}
	}
	expected := p.Fingerprint
	p.Fingerprint = ""
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	sum := sha256.Sum256(raw)
	if expected != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("dev plan fingerprint mismatch")
	}
	return nil
}
