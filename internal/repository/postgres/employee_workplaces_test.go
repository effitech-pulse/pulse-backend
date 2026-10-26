package postgres

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/jackc/pgx/v5/pgconn"
	"testing"
)

func TestWorkplaceForeignKeyConflict(t *testing.T) {
	e := translate(&pgconn.PgError{Code: "23503", ConstraintName: "auth_user_workplace_ngdu_id_fkey"})
	d, ok := e.(*domain.Error)
	if !ok || d.Kind != domain.Duplicate || d.Message != "workplace_reference_in_use" {
		t.Fatal(e)
	}
}
