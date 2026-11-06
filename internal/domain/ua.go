package domain

import (
	"fmt"
	"strings"
	"time"
)

const UACatalogVersion = "ua-catalog-v1"
const UATimezone = "Europe/Moscow"

// UAPolicy содержит только утверждённый организацией серверный текст.
type UAPolicy struct {
	Approved           bool     `json:"approved"`
	Version            string   `json:"version"`
	Purpose            string   `json:"purpose"`
	EmployeeRecipients []string `json:"employee_recipients"`
	ContactText        string   `json:"contact_text"`
	NoticeText         string   `json:"notice_text"`
}

func (p UAPolicy) Validate() error {
	if !p.Approved {
		return nil
	}
	for _, s := range append([]string{p.Version, p.Purpose, p.ContactText, p.NoticeText}, p.EmployeeRecipients...) {
		v := strings.ToLower(strings.TrimSpace(s))
		if v == "" || strings.Contains(v, "todo") || strings.Contains(v, "example.com") || strings.Contains(v, "placeholder") || strings.Contains(v, "заполнить") {
			return fmt.Errorf("UA requires approved policy text")
		}
	}
	if len(p.EmployeeRecipients) == 0 {
		return fmt.Errorf("UA requires recipient categories")
	}
	return nil
}

type UARetention struct {
	UsageFullDays    int `json:"usage_full_days"`
	TerminalTaskDays int `json:"terminal_task_days"`
	FeedbackDays     int `json:"feedback_days"`
	ErasureMaxDays   int `json:"erasure_max_days"`
	BackupMaxDays    int `json:"backup_max_days"`
}

func DefaultUARetention() UARetention { return UARetention{90, 365, 180, 30, 35} }

type UAGate struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason"`
}
type UACollectionCapability struct {
	Enabled        bool    `json:"enabled"`
	Reason         string  `json:"reason"`
	Token          *string `json:"token"`
	TokenExpiresAt *string `json:"token_expires_at"`
}
type UANoticeState struct {
	Required       bool    `json:"required"`
	Version        string  `json:"version"`
	AcknowledgedAt *string `json:"acknowledged_at"`
}
type UACapabilities struct {
	SchemaVersion          string                 `json:"schema_version"`
	CatalogVersion         string                 `json:"catalog_version"`
	PolicyVersion          string                 `json:"policy_version"`
	Generation             string                 `json:"generation"`
	Timezone               string                 `json:"timezone"`
	Tasks                  UAGate                 `json:"tasks"`
	SelfHistory            UAGate                 `json:"self_history"`
	SelfUsage              UAGate                 `json:"self_usage"`
	ManagerWork            UAGate                 `json:"manager_work"`
	ManagerUsage           UAGate                 `json:"manager_usage"`
	Product                UAGate                 `json:"product"`
	Feedback               UAGate                 `json:"feedback"`
	CanCreatePersonal      bool                   `json:"can_create_personal"`
	CanManageTasks         bool                   `json:"can_manage_tasks"`
	CanReadEmployeeResults bool                   `json:"can_read_employee_results"`
	CanReadEmployeeUsage   bool                   `json:"can_read_employee_usage"`
	Collection             UACollectionCapability `json:"collection"`
	Notice                 UANoticeState          `json:"notice"`
	Retention              UARetention            `json:"retention"`
	WindowsDays            []int                  `json:"windows_days"`
	DefaultWindowDays      int                    `json:"default_window_days"`
}
type UAPolicyView struct {
	Version                  string      `json:"version"`
	Purpose                  string      `json:"purpose"`
	CatalogVersion           string      `json:"catalog_version"`
	EmployeeRecipients       []string    `json:"employee_recipients"`
	Retention                UARetention `json:"retention"`
	ContactText              string      `json:"contact_text"`
	NoticeText               string      `json:"notice_text"`
	AcknowledgementIsConsent bool        `json:"acknowledgement_is_consent"`
}
type UANoticeInput struct {
	RequestID     string
	PolicyVersion string
}
type UANoticeReceipt struct {
	PolicyVersion  string `json:"policy_version"`
	AcknowledgedAt string `json:"acknowledged_at"`
}
type UAActivation struct {
	Generation      int64
	Tasks           bool
	SelfHistory     bool
	Collection      bool
	ManagerUsage    bool
	Product         bool
	Feedback        bool
	PolicyApproved  bool
	PolicyVersion   string
	CatalogVersion  string
	RestoreReady    bool
	LedgerWatermark int64
}
type UAAccessState struct {
	Authorization       AuthorizationSnapshot
	Activation          UAActivation
	AcknowledgedAt      *time.Time
	Enrolled            bool
	CohortID            string
	SessionVerified     bool
	EmployeePermissions []Permission
}

// UAError не содержит идентификаторов, SQL или клиентского содержимого.
type UAError struct {
	Kind   Kind
	Detail string
}

func (e *UAError) Unwrap() error              { return NewError(e.Kind, e.Detail) }
func (e *UAError) Error() string              { return string(e.Kind) + ": " + e.Detail }
func UAErrorf(kind Kind, detail string) error { return &UAError{kind, detail} }
func UATimestamp(t time.Time) string          { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }
