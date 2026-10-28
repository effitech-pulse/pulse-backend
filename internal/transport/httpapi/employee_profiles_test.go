package httpapi

import (
	"encoding/json"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestEmployeeProfileStrictDTO(t *testing.T) {
	base := `{"id":"7","login":"valid","name":"Имя","active":true,"revision":"1","role_ids":[],"group_ids":[],"profile":{"revision":"1","job_title":null,"workplace":{"organization":null,"division":null,"department":null},"manager_id":null}}`
	var v userChangeDTO
	if e := json.Unmarshal([]byte(base), &v); e != nil {
		t.Fatal(e)
	}
	if e := service.ValidateAccessChange(changeDTO{User: &v}.value()); e != nil {
		t.Fatal(e)
	}
	for _, body := range []string{strings.Replace(base, `"revision":"1","job_title"`, `"revision":1,"job_title"`, 1), strings.Replace(base, `"manager_id":null`, `"manager_id":"01"`, 1), strings.Replace(base, `"department":null`, `"department":null,"permissions":[]`, 1), strings.Replace(base, `"job_title":null`, `"job_title":null,"active":true`, 1)} {
		if e := json.Unmarshal([]byte(body), &v); e == nil {
			t.Fatal("unknown/unsafe DTO accepted", body)
		}
	}
	for _, body := range []string{strings.Replace(base, `"job_title":null,`, "", 1), strings.Replace(base, `"department":null`, `"department_missing":null`, 1)} {
		var v userChangeDTO
		if e := json.Unmarshal([]byte(body), &v); e != nil {
			continue
		}
		if e := service.ValidateAccessChange(changeDTO{User: &v}.value()); e == nil {
			t.Fatal("missing field accepted")
		}
	}
	p := domain.ManagedProfile{Revision: 9007199254740993}
	raw, e := json.Marshal(p)
	if e != nil || !strings.Contains(string(raw), `"revision":"9007199254740993"`) || !strings.Contains(string(raw), `"manager_id":null`) {
		t.Fatal(string(raw), e)
	}
}

func TestWorkplaceReferenceStrictSignedIDs(t *testing.T) {
	for _, id := range []string{"0", "-1", "9007199254740993", "9223372036854775807", "-9223372036854775808"} {
		body := `{"revision":"1","job_title":null,"workplace":{"organization":null,"division":null,"department":null,"reference":{"ngdu_id":"` + id + `","department_id":"0"}},"manager_id":null}`
		var p profileInputDTO
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("valid signed ID %s: %v", id, err)
		}
		raw, _ := json.Marshal(service.NormalizeProfile(p.value()).Workplace)
		if !strings.Contains(string(raw), `"ngdu_id":"`+id+`"`) {
			t.Fatal(string(raw))
		}
	}
	for _, ref := range []string{`{"ngdu_id":"01","department_id":null}`, `{"ngdu_id":"-0","department_id":null}`, `{"ngdu_id":"+1","department_id":null}`, `{"ngdu_id":1,"department_id":null}`, `{"ngdu_id":"9223372036854775808","department_id":null}`, `{"ngdu_id":"1"}`, `{"department_id":null}`, `{"ngdu_id":null,"department_id":null}`, `{"ngdu_id":"1","department_id":null,"name":"bad"}`} {
		var p profileInputDTO
		body := `{"workplace":{"reference":` + ref + `}}`
		if err := json.Unmarshal([]byte(body), &p); err == nil {
			t.Fatalf("invalid ref accepted: %s", ref)
		}
	}
	var p profileInputDTO
	if err := json.Unmarshal([]byte(`{"workplace":{"reference_names":null}}`), &p); err == nil {
		t.Fatal("read-only projection accepted")
	}
}

func TestEmployeePersonalFieldsDTO(t *testing.T) {
	var p profileInputDTO
	if err := json.Unmarshal([]byte(`{"first_name":"  Иван  ","last_name":"Иванов","middle_name":null,"birth_date":"2000-02-29"}`), &p); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p.value())
	if !strings.Contains(string(raw), `"first_name"`) || !strings.Contains(string(raw), `2000-02-29`) {
		t.Fatal(string(raw))
	}
}

func TestPersonalProfileValidationHTTPError(t *testing.T) {
	for _, tc := range []struct{ key, value, code string }{{"first_name", strings.Repeat("я", 121), "profile_first_name_invalid"}, {"last_name", strings.Repeat("я", 121), "profile_last_name_invalid"}, {"middle_name", strings.Repeat("я", 121), "profile_middle_name_invalid"}, {"birth_date", "2001-02-29", "profile_birth_date_invalid"}} {
		raw := `{"revision":"1","job_title":null,"workplace":{"organization":null,"division":null,"department":null},"manager_id":null,"` + tc.key + `":"` + tc.value + `"}`
		var p profileInputDTO
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		id := int64(7)
		err := service.ValidateProfile(&domain.UserAccessChange{ID: &id, Profile: domain.Field[domain.ProfileInput]{Present: true, Value: p.value()}})
		if err == nil {
			t.Fatal("invalid personal field accepted")
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", nil)
		writeError(c, err)
		if w.Code != 422 || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), tc.value) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for _, raw := range []string{`{"birth_date":20000101}`, `{"first_name":12}`, `{"birth_date":"2000-01-01","secret":true}`} {
		var p profileInputDTO
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("strict decoder accepted", raw)
		}
	}
}
