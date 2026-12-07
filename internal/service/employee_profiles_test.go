package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestEmployeeProfileValidation(t *testing.T) {
	id := int64(1)
	for _, tc := range []struct {
		title string
		valid bool
	}{{strings.Repeat("я", 200), true}, {strings.Repeat("я", 201), false}, {"  Инженер  ", true}} {
		p := domain.ProfileInput{Revision: domain.Field[int64]{Present: true, Value: 1}, JobTitle: domain.Field[string]{Present: true, Value: tc.title}, Workplace: domain.Field[domain.WorkplaceInput]{Present: true, Value: domain.WorkplaceInput{Organization: domain.Field[string]{Present: true, Null: true}, Division: domain.Field[string]{Present: true, Null: true}, Department: domain.Field[string]{Present: true, Null: true}}}, ManagerID: domain.Field[int64]{Present: true, Null: true}}
		c := domain.AccessChange{User: &domain.UserAccessChange{ID: &id, Revision: 1, Login: "valid", Name: "Имя", Profile: domain.Field[domain.ProfileInput]{Present: true, Value: p}}}
		if e := ValidateAccessChange(c); (e == nil) != tc.valid {
			t.Fatalf("valid=%v error=%v", tc.valid, e)
		}
	}
	c := domain.AccessChange{User: &domain.UserAccessChange{ID: &id, Revision: 1, Login: "valid", Name: "Имя", Profile: domain.Field[domain.ProfileInput]{Present: true, Null: true}}}
	if ValidateAccessChange(c) == nil {
		t.Fatal("null profile accepted")
	}
}

func TestPersonalProfileValidation(t *testing.T) {
	for _, tc := range []struct {
		date  string
		valid bool
	}{{"2000-02-29", true}, {"0001-01-01", true}, {"2001-02-29", false}, {"2000-2-01", false}, {"2999-01-01", false}, {"2000-01-01T00:00:00Z", false}, {" ", true}} {
		var p domain.ProfileInput
		if err := json.Unmarshal([]byte(`{"job_title":null,"workplace":{"organization":null,"division":null,"department":null},"manager_id":null}`), &p); err != nil {
			t.Fatal(err)
		}
		// Field's HTTP decoder uses decimal revision; use domain value explicitly.
		p.Revision = domain.Field[int64]{Present: true, Value: 1}
		p.BirthDate = domain.Field[string]{Present: true, Value: tc.date}
		id := int64(1)
		if err := ValidateProfile(&domain.UserAccessChange{ID: &id, Profile: domain.Field[domain.ProfileInput]{Present: true, Value: p}}); (err == nil) != tc.valid {
			t.Fatalf("date %q valid=%v err=%v", tc.date, tc.valid, err)
		}
	}
}

func TestPersonalNameBoundaries(t *testing.T) {
	for _, tc := range []struct{ key, code string }{{"first_name", "profile_first_name_invalid"}, {"last_name", "profile_last_name_invalid"}, {"middle_name", "profile_middle_name_invalid"}} {
		for _, size := range []int{120, 121} {
			var p domain.ProfileInput
			raw := `{"job_title":null,"workplace":{"organization":null,"division":null,"department":null},"manager_id":null,"` + tc.key + `":"  ` + strings.Repeat("я", size) + `  "}`
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				t.Fatal(err)
			}
			p.Revision = domain.Field[int64]{Present: true, Value: 1}
			id := int64(1)
			err := ValidateProfile(&domain.UserAccessChange{ID: &id, Profile: domain.Field[domain.ProfileInput]{Present: true, Value: p}})
			if size == 120 && err != nil || size == 121 && (err == nil || err.Error() != tc.code) {
				t.Fatalf("%s size%d: %v", tc.key, size, err)
			}
		}
	}
}
