package audit

import (
	"errors"
	"regexp"
)

const (
	DefaultHistoryLimit = 50
	MaxHistoryLimit     = 500
)

var (
	ErrInvalidHistoryQuery = errors.New("invalid audit history query")
	historyVersion         = regexp.MustCompile("^[0-9]{14}$")
)

// HistoryQuery filters the journal. BeforeEventID is an exclusive cursor.
type HistoryQuery struct {
	RunID         string
	Version       string
	BeforeEventID int64
	Limit         int
}

func (q HistoryQuery) Validate() error {
	if q.Limit < 0 || q.Limit > MaxHistoryLimit || q.BeforeEventID < 0 ||
		(q.RunID != "" && !label.MatchString(q.RunID)) ||
		(q.Version != "" && !historyVersion.MatchString(q.Version)) {
		return ErrInvalidHistoryQuery
	}
	return nil
}

// HistoryPage contains events from one read-only snapshot, newest ID first.
type HistoryPage struct {
	SchemaVersion     int     `json:"schema_version"`
	JournalExists     bool    `json:"journal_exists"`
	Events            []Event `json:"events"`
	NextBeforeEventID int64   `json:"next_before_event_id,omitempty"`
}
