package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *TableExports) readFileJobsExport(ctx context.Context, in domain.TableExportSelection, req domain.TableRequest) (domain.ExportDocument, error) {
	ctx, _, _, e := s.deps.FileJobs.checks.authorize(ctx, *in.Context.WellID, "filechecks.read")
	if e != nil {
		return domain.ExportDocument{}, e
	}
	store, ok := s.deps.FileJobs.store.(tableJobsStore)
	if !ok {
		return domain.ExportDocument{}, unavailableExport()
	}
	rows, e := store.FileJobsTable(ctx, *in.Context.WellID, req)
	states := map[domain.FileJobState]string{"pending_dispatch": "Проверка принята. Ожидает отправки", "queued": "Ожидает обработки", "running": "Выполняется", "retry_wait": "Ожидает повтора после сбоя обработки", "cancel_requested": "Отмена запрошена. Текущий расчёт ещё может завершиться", "succeeded": "Результат сохранён", "failed": "Проверка завершилась ошибкой", "quarantined": "Обработка остановлена", "cancelled": "Проверка отменена", "expired": "Срок обработки истёк", "revoked": "Проверка недоступна"}
	return projectExport(in, rows, e, map[string]func(domain.FileJobStatus) domain.ExportCell{"created_at": func(r domain.FileJobStatus) domain.ExportCell {
		return exportString(exportDateTime(r.CreatedAt) + " МСК")
	}, "state": func(r domain.FileJobStatus) domain.ExportCell {
		v := states[r.State]
		if v == "" {
			v = "Состояние не передано"
		}
		return exportString(v)
	}, "model_name": func(r domain.FileJobStatus) domain.ExportCell {
		v := r.Execution.ModelName
		if v == "" {
			v = "Не передана"
		}
		return exportString(v)
	}})
}
func (s *TableExports) readEventsExport(ctx context.Context, in domain.TableExportSelection, req domain.TableRequest) (domain.ExportDocument, error) {
	scope, e := s.deps.Events.readScope(ctx)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	store, ok := s.deps.Events.store.(tableEventsStore)
	if !ok {
		return domain.ExportDocument{}, unavailableExport()
	}
	records, e := store.EventsTable(ctx, scope, req)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	rows := domain.TableRows[domain.EventSummary]{HasMore: records.HasMore}
	for _, r := range records.Items {
		v, e := s.deps.Events.summary(r)
		if e != nil {
			return domain.ExportDocument{}, e
		}
		rows.Items = append(rows.Items, v)
	}
	titles := map[string]string{"manual_check.saved.v1": "Проверка сохранена", "review.check.recorded.v1": "Обработка проверки изменена", "review.alert.recorded.v1": "Обработка тревоги изменена", "well.metadata_changed.v1": "Карточка скважины изменена", "well.archived.v1": "Скважина архивирована", "well.restored.v1": "Скважина восстановлена"}
	return projectExport(in, rows, nil, map[string]func(domain.EventSummary) domain.ExportCell{"event_type": func(r domain.EventSummary) domain.ExportCell { return exportString(titles[r.EventType]) }, "well": func(r domain.EventSummary) domain.ExportCell {
		number := "—"
		if r.Well.WellNumber != nil {
			number = *r.Well.WellNumber
		}
		return exportString(fmt.Sprintf("№ %s\nID Pulse %d", number, r.Well.ID))
	}, "archive": func(r domain.EventSummary) domain.ExportCell {
		if r.Well.ArchivedAt != nil {
			return exportString("В архиве")
		}
		return exportString("Вне архива")
	}, "occurred_at": func(r domain.EventSummary) domain.ExportCell {
		return exportString(r.OccurredAt.UTC().Format("02.01.2006, 15:04:05.999999999 UTC"))
	}, "actor": func(r domain.EventSummary) domain.ExportCell {
		switch r.Actor.Kind {
		case "unknown":
			return exportString("Автор неизвестен")
		case "shared":
			return exportString("Общий доступ")
		case "service":
			return exportString("Сервис")
		}
		return exportFallback(r.Actor.Name, "Пользователь")
	}, "outcome": func(r domain.EventSummary) domain.ExportCell { return exportString(exportOutcome(r.Outcome)) }})
}
func exportOutcome(v domain.EventOutcome) string {
	verdict := "Результат не указан"
	if v.Verdict != nil {
		verdict = checkVerdictExport(*v.Verdict)
	}
	status, conclusion := "Не указано", "Не указано"
	if v.ReviewStatus != nil {
		status = map[string]string{"new": "Новое", "in_progress": "В работе", "closed": "Закрыто"}[*v.ReviewStatus]
	}
	if v.Conclusion != nil {
		conclusion = map[string]string{"confirmed": "Подтверждено", "not_confirmed": "Не подтверждено", "inconclusive": "Недостаточно оснований"}[*v.Conclusion]
	}
	return verdict + "\n" + status + " · " + conclusion
}
func (s *TableExports) readEquipmentWorkExport(ctx context.Context, in domain.TableExportSelection, req domain.TableRequest) (domain.ExportDocument, error) {
	switch in.ReportKey {
	case "equipmenthistory":
		if s.deps.EquipmentPassports == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		v := s.deps.EquipmentPassports
		rows, e := v.store.PassportHistoryTable(ctx, v.policy(), domain.PassportID(*in.Context.WellID), req)
		slots := map[domain.PassportSlot]string{"pump": "Насос", "motor": "ПЭД", "control_station": "Станция управления"}
		actions := map[domain.PassportAction]string{"register": "Добавить сведения", "update": "Исправить сведения", "replace": "Заменить", "correct": "Исправить запись", "close": "Снять", "void": "Аннулировать запись"}
		return projectExport(in, rows, e, map[string]func(domain.PassportEvent) domain.ExportCell{"time": func(r domain.PassportEvent) domain.ExportCell {
			return exportString(exportDateTime(r.RecordedAt) + "\n" + r.Actor.Name + " · " + string(r.Source))
		}, "slot-action": func(r domain.PassportEvent) domain.ExportCell {
			return exportString(slots[r.Slot] + " · " + actions[r.Action])
		}, "changes-reason": func(r domain.PassportEvent) domain.ExportCell {
			reason := r.Reason
			if reason == "" {
				reason = "Причина не указана"
			}
			return exportString(fmt.Sprintf("%s\n%d → %d эпизодов", reason, len(r.Diff.Before), len(r.Diff.After)))
		}, "revision": func(r domain.PassportEvent) domain.ExportCell { return exportInt(int64(r.Revision)) }})
	case "workrecords":
		if s.deps.WorkRecords == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		v := s.deps.WorkRecords
		rows, e := v.store.WorkTable(ctx, v.policy(), domain.PassportID(*in.Context.WellID), req)
		kinds := map[string]string{"maintenance": "Обслуживание", "repair": "Ремонт", "inspection": "Осмотр", "replacement": "Замена", "other": "Другая работа"}
		return projectExport(in, rows, e, map[string]func(domain.WorkRecord) domain.ExportCell{"completed_on": func(r domain.WorkRecord) domain.ExportCell {
			if r.CompletedOn == nil {
				return domain.ExportCell{}
			}
			parts := strings.Split(string(*r.CompletedOn), "-")
			if len(parts) == 3 {
				return exportString(parts[2] + "." + parts[1] + "." + parts[0])
			}
			return exportString(string(*r.CompletedOn))
		}, "kind": func(r domain.WorkRecord) domain.ExportCell { return exportString(kinds[r.Kind]) }, "description": func(r domain.WorkRecord) domain.ExportCell { return exportString(r.Description) }, "performer": func(r domain.WorkRecord) domain.ExportCell { return exportFallback(r.Performer, "Не указан") }, "state": func(r domain.WorkRecord) domain.ExportCell {
			if r.State == "voided" {
				return exportString("Аннулирована")
			}
			return exportString("Внесена")
		}})
	case "workhistory":
		if s.deps.WorkRecords == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		v := s.deps.WorkRecords
		rows, e := v.store.WorkHistory(ctx, v.policy(), domain.PassportID(*in.Context.RecordID), req)
		return projectExport(in, rows, e, map[string]func(domain.WorkEvent) domain.ExportCell{"recorded_at": func(r domain.WorkEvent) domain.ExportCell { return exportString(exportDateTime(r.RecordedAt)) }, "actor_name": func(r domain.WorkEvent) domain.ExportCell { return exportString(r.Actor.Name) }, "action": func(r domain.WorkEvent) domain.ExportCell { return exportString(r.Action) }, "reason": func(r domain.WorkEvent) domain.ExportCell { return exportString(r.Reason) }, "revision": func(r domain.WorkEvent) domain.ExportCell { return exportInt(int64(r.Revision)) }})
	}
	return domain.ExportDocument{}, invalidExport()
}
