package service

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type workBlockingCodec struct{ enter chan context.Context }

func (c workBlockingCodec) Decode(ctx context.Context, _ io.Reader) (domain.WorkWorkbook, error) {
	c.enter <- ctx
	<-ctx.Done()
	return domain.WorkWorkbook{}, ctx.Err()
}
func (workBlockingCodec) Encode(context.Context, io.Writer, domain.WorkExport) error { return nil }

type workAdmissionStore struct{ WorkRecordStore }

func workAdmissionActor(id int64) context.Context {
	ctx := passportServiceActor(id)
	p, _ := domain.CurrentPrincipal(ctx)
	a := *p.Authorization
	a.Permissions = append(a.Permissions, "work_records.read", "work_records.update", "work_records.import")
	p.Authorization = &a
	return domain.WithPrincipal(ctx, p)
}
func TestWorkSharesPassportProcessAdmission(t *testing.T) {
	entered := make(chan context.Context, 2)
	work, e := NewWorkRecords(&workAdmissionStore{}, workBlockingCodec{enter: entered}, WorkOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	passport, e := NewEquipmentPassports(&passportTestStore{}, passportTestCodec{enter: entered}, PassportOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(workAdmissionActor(8101))
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := work.Import(ctx, strings.NewReader("x")); done <- e }()
	<-entered
	if _, e = passport.Import(workAdmissionActor(8101), strings.NewReader("x")); e == nil {
		t.Fatal("same actor doubled quota through route family")
	}
	ctx2, cancel2 := context.WithCancel(workAdmissionActor(8102))
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { _, e := passport.Import(ctx2, strings.NewReader("x")); done2 <- e }()
	<-entered
	if _, e = work.Import(workAdmissionActor(8103), strings.NewReader("x")); e == nil {
		t.Fatal("process doubled quota")
	}
	cancel()
	<-done
	cancel2()
	<-done2
}
