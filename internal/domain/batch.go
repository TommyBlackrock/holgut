package domain

import (
	"errors"
	"time"
)

type Batch struct {
	Table, Key string
}

type BatchOptions struct {
	Size             int
	Limit            int
	Delay            time.Duration
	Timeout          time.Duration
	StatementTimeout time.Duration
	LockTimeout      time.Duration
}

func (o BatchOptions) Defaults() BatchOptions {
	if o.Size == 0 {
		o.Size = 1000
	}
	if o.Timeout == 0 {
		o.Timeout = time.Hour
	}
	if o.StatementTimeout == 0 {
		o.StatementTimeout = 30 * time.Second
	}
	if o.LockTimeout == 0 {
		o.LockTimeout = 3 * time.Second
	}
	return o
}

func (o BatchOptions) Validate() error {
	o = o.Defaults()
	if o.Size < 1 || o.Size > 100000 || o.Limit < 0 || o.Delay < 0 || o.Timeout < 0 {
		return errors.New("batch size must be 1..100000; limit, delay and timeout cannot be negative")
	}
	for _, v := range []time.Duration{o.StatementTimeout, o.LockTimeout} {
		if v < time.Millisecond || v > 24*time.Hour {
			return errors.New("batch statement and lock timeouts must be between 1ms and 24h")
		}
	}
	return nil
}

const (
	BatchRunning   = "running"
	BatchPaused    = "paused"
	BatchFailed    = "failed"
	BatchCompleted = "completed"
	BatchCancelled = "cancelled"
)

type BatchProgress struct {
	Version   string    `json:"version"`
	Direction Direction `json:"direction"`
	State     string    `json:"state"`
	Cursor    *int64    `json:"cursor"`
	HighWater *int64    `json:"high_water"`
	Processed int64     `json:"processed"`
	Batches   int64     `json:"batches"`
	Failures  int64     `json:"failures"`
	UpdatedAt time.Time `json:"updated_at"`
	ErrorCode string    `json:"error_code"`
	RunID     string    `json:"run_id"`
}

type Checkpoint struct {
	BatchProgress
	Name          string
	Checksum      string
	Revision      int64
	TableOID      int64
	EstimatedRows int64
}
