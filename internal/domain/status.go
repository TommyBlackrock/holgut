package domain

import (
	"time"
)

type Status string

const (
	StatusApplied    Status = "applied"
	StatusFailed     Status = "failed"
	StatusRolledBack Status = "rolled_back"
	StatusPending    Status = "pending"
	StatusChanged    Status = "changed"
	StatusOrphaned   Status = "orphaned"
)

type VersionRecord struct {
	Version      string
	Name         string
	Status       Status
	Checksum     string
	AppliedAt    *time.Time
	UpdatedAt    time.Time
	DurationMS   int64
	ErrorMessage string
}

type StatusRow struct {
	Version      string
	Name         string
	Status       Status
	UpdatedAt    time.Time
	DurationMS   int64
	ErrorMessage string
}
