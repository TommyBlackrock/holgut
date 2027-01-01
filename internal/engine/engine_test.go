package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
)

func TestEngineLockErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*Engine, context.Context) (Report, error)
	}{
		{"up", (*Engine).Up},
		{"down", (*Engine).Down},
		{"redo", (*Engine).Redo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &callRecorder{}
			locker := &fakeLocker{recorder: recorder, acquireErr: context.DeadlineExceeded}
			e := New(&fakeSource{recorder: recorder}, nil, locker)
			if _, err := tc.run(e, t.Context()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected lock deadline, got %v", err)
			}
			if !slices.Equal(recorder.calls, []string{"source.all", "lock.acquire"}) {
				t.Fatalf("calls on failed acquire: %v", recorder.calls)
			}

			recorder.calls = nil
			locker.acquireErr = nil
			locker.releaseErr = errors.New("unlock failed")
			locker.store = &fakeStore{recorder: recorder, prepareErr: context.Canceled}
			_, err := tc.run(e, t.Context())
			if !errors.Is(err, context.Canceled) || !errors.Is(err, locker.releaseErr) {
				t.Fatalf("expected both cancellation and unlock errors, got %v", err)
			}
			want := []string{"source.all", "lock.acquire", "store.prepare", "lock.release"}
			if !slices.Equal(recorder.calls, want) {
				t.Fatalf("calls = %v, want %v", recorder.calls, want)
			}
		})
	}
}

func TestRedoPreflightsUpBeforeRollingBack(t *testing.T) {
	recorder := &callRecorder{}
	blocked := errors.New("unsafe up")
	migration := newMigration("20261231000001", "existing", "sum")
	migration.UpBlocked = blocked
	src := &fakeSource{recorder: recorder, migrations: []domain.Migration{migration}}
	store := &fakeStore{recorder: recorder, applied: []domain.VersionRecord{
		newAppliedRecord(migration.Version, migration.Name, migration.Checksum),
	}}
	e := New(src, store, &fakeLocker{recorder: recorder, store: store})
	report, err := e.Redo(t.Context())
	if !errors.Is(err, blocked) || len(report.RolledBack) != 0 {
		t.Fatalf("Redo() = %+v, %v", report, err)
	}
	want := []string{"source.all", "lock.acquire", "store.prepare", "store.version_records", "lock.release"}
	if !slices.Equal(recorder.calls, want) {
		t.Fatalf("unexpected side effects: %v", recorder.calls)
	}
}

func TestEngineUpAppliesPendingMigrations(t *testing.T) {
	recorder := &callRecorder{}

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
	}

	txStore := &fakeTxStore{recorder: recorder}
	store := &fakeStore{
		recorder: recorder,
		applied:  applied,
		txStore:  txStore,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Up(context.Background())
	if err != nil {
		t.Fatalf("Up() error = %v", err)
	}

	wantPlanned := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Planned), wantPlanned) {
		t.Fatalf("planned = %v, want %v", migrationVersions(report.Planned), wantPlanned)
	}

	wantApplied := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Applied), wantApplied) {
		t.Fatalf("applied = %v, want %v", migrationVersions(report.Applied), wantApplied)
	}

	wantCalls := []string{
		"source.all",
		"lock.acquire",
		"store.prepare",
		"store.version_records",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:up",
		"tx.mark_applied:20260701120002",
		"tx.event:succeeded",
		"store.with_tx.commit",
		"lock.release",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestEngineUpMarksFailedAndStopsWhenMigrationFails(t *testing.T) {
	recorder := &callRecorder{}
	execErr := errors.New("exec migration failed")

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	txStore := &fakeTxStore{
		recorder: recorder,
		execErrByVersion: map[string]error{
			"20260701120002": execErr,
		},
	}
	store := &fakeStore{
		recorder: recorder,
		txStore:  txStore,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Up(context.Background())
	if !errors.Is(err, execErr) {
		t.Fatalf("Up() error = %v, want execErr", err)
	}

	wantPlanned := []string{
		"20260701120001",
		"20260701120002",
		"20260701120003",
	}
	if !slices.Equal(migrationVersions(report.Planned), wantPlanned) {
		t.Fatalf("planned = %v, want %v", migrationVersions(report.Planned), wantPlanned)
	}

	wantApplied := []string{"20260701120001"}
	if !slices.Equal(migrationVersions(report.Applied), wantApplied) {
		t.Fatalf("applied = %v, want %v", migrationVersions(report.Applied), wantApplied)
	}

	if store.markFailedCalls != 1 {
		t.Fatalf("markFailedCalls = %d, want 1", store.markFailedCalls)
	}

	wantCalls := []string{
		"source.all",
		"lock.acquire",
		"store.prepare",
		"store.version_records",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120001:up",
		"tx.mark_applied:20260701120001",
		"tx.event:succeeded",
		"store.with_tx.commit",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:up",
		"store.with_tx.rollback",
		"store.event:failed",
		"store.mark_failed:20260701120002",
		"lock.release",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestEngineDownRollsBackLatestAppliedMigration(t *testing.T) {
	recorder := &callRecorder{}

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	txStore := &fakeTxStore{recorder: recorder}
	store := &fakeStore{
		recorder: recorder,
		applied:  applied,
		txStore:  txStore,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Down(context.Background())
	if err != nil {
		t.Fatalf("Down() error = %v", err)
	}

	wantPlanned := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Planned), wantPlanned) {
		t.Fatalf("planned = %v, want %v", migrationVersions(report.Planned), wantPlanned)
	}

	wantRolledBack := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.RolledBack), wantRolledBack) {
		t.Fatalf("rolled back = %v, want %v", migrationVersions(report.RolledBack), wantRolledBack)
	}

	wantCalls := []string{
		"source.all",
		"lock.acquire",
		"store.prepare",
		"store.version_records",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:down",
		"tx.mark_rolled_back:20260701120002",
		"tx.event:succeeded",
		"store.with_tx.commit",
		"lock.release",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestEngineDownMarksFailedWhenRollbackMigrationFails(t *testing.T) {
	recorder := &callRecorder{}
	rollbackErr := errors.New("rollback migration failed")

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	txStore := &fakeTxStore{
		recorder: recorder,
		execErrByVersion: map[string]error{
			"20260701120002": rollbackErr,
		},
	}
	store := &fakeStore{
		recorder: recorder,
		applied:  applied,
		txStore:  txStore,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Down(context.Background())
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("Down() error = %v, want rollbackErr", err)
	}

	wantPlanned := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Planned), wantPlanned) {
		t.Fatalf("planned = %v, want %v", migrationVersions(report.Planned), wantPlanned)
	}

	if len(report.RolledBack) != 0 {
		t.Fatalf("rolled back = %v, want empty", migrationVersions(report.RolledBack))
	}

	if store.markFailedCalls != 1 {
		t.Fatalf("markFailedCalls = %d, want 1", store.markFailedCalls)
	}

	wantCalls := []string{
		"source.all",
		"lock.acquire",
		"store.prepare",
		"store.version_records",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:down",
		"store.with_tx.rollback",
		"store.event:failed",
		"store.mark_failed:20260701120002",
		"lock.release",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestEngineRedoRollsBackAndAppliesLatestMigration(t *testing.T) {
	recorder := &callRecorder{}

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
		newMigration("20260701120003", "create_comments", "checksum-3"),
	}

	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	txStore := &fakeTxStore{recorder: recorder}
	store := &fakeStore{
		recorder: recorder,
		applied:  applied,
		txStore:  txStore,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Redo(context.Background())
	if err != nil {
		t.Fatalf("Redo() error = %v", err)
	}

	wantPlanned := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Planned), wantPlanned) {
		t.Fatalf("planned = %v, want %v", migrationVersions(report.Planned), wantPlanned)
	}

	wantRolledBack := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.RolledBack), wantRolledBack) {
		t.Fatalf("rolled back = %v, want %v", migrationVersions(report.RolledBack), wantRolledBack)
	}

	wantApplied := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.Applied), wantApplied) {
		t.Fatalf("applied = %v, want %v", migrationVersions(report.Applied), wantApplied)
	}

	wantCalls := []string{
		"source.all",
		"lock.acquire",
		"store.prepare",
		"store.version_records",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:down",
		"tx.mark_rolled_back:20260701120002",
		"tx.event:succeeded",
		"store.with_tx.commit",
		"store.event:started",
		"store.with_tx.begin",
		"tx.exec:20260701120002:up",
		"tx.mark_applied:20260701120002",
		"tx.event:succeeded",
		"store.with_tx.commit",
		"lock.release",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestEngineRedoMarksFailedWhenDownFails(t *testing.T) {
	recorder := &callRecorder{}
	downErr := errors.New("redo down failed")

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
	}
	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	txStore := &fakeTxStore{
		recorder: recorder,
		execErrByVersionDirection: map[string]error{
			execKey("20260701120002", domain.DirectionDown): downErr,
		},
	}
	store := &fakeStore{recorder: recorder, applied: applied, txStore: txStore}
	source := &fakeSource{recorder: recorder, migrations: migrations}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Redo(context.Background())
	if !errors.Is(err, downErr) {
		t.Fatalf("Redo() error = %v, want downErr", err)
	}

	if len(report.RolledBack) != 0 {
		t.Fatalf("rolled back = %v, want empty", migrationVersions(report.RolledBack))
	}
	if len(report.Applied) != 0 {
		t.Fatalf("applied = %v, want empty", migrationVersions(report.Applied))
	}
	if store.markFailedCalls != 1 {
		t.Fatalf("markFailedCalls = %d, want 1", store.markFailedCalls)
	}
}

func TestEngineRedoMarksFailedWhenUpFails(t *testing.T) {
	recorder := &callRecorder{}
	upErr := errors.New("redo up failed")

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "checksum-2"),
	}
	applied := []domain.VersionRecord{
		newAppliedRecord("20260701120001", "create_users", "checksum-1"),
		newAppliedRecord("20260701120002", "create_posts", "checksum-2"),
	}

	txStore := &fakeTxStore{
		recorder: recorder,
		execErrByVersionDirection: map[string]error{
			execKey("20260701120002", domain.DirectionUp): upErr,
		},
	}
	store := &fakeStore{recorder: recorder, applied: applied, txStore: txStore}
	source := &fakeSource{recorder: recorder, migrations: migrations}
	locker := &fakeLocker{recorder: recorder, store: store}

	engine := New(source, store, locker)

	report, err := engine.Redo(context.Background())
	if !errors.Is(err, upErr) {
		t.Fatalf("Redo() error = %v, want upErr", err)
	}

	wantRolledBack := []string{"20260701120002"}
	if !slices.Equal(migrationVersions(report.RolledBack), wantRolledBack) {
		t.Fatalf("rolled back = %v, want %v", migrationVersions(report.RolledBack), wantRolledBack)
	}
	if len(report.Applied) != 0 {
		t.Fatalf("applied = %v, want empty", migrationVersions(report.Applied))
	}
	if store.markFailedCalls != 1 {
		t.Fatalf("markFailedCalls = %d, want 1", store.markFailedCalls)
	}
}

func TestEngineStatusReturnsMergedStatusRows(t *testing.T) {
	recorder := &callRecorder{}

	updatedAt := time.Date(2026, 7, 13, 10, 0, 0, 0, time.UTC)

	migrations := []domain.Migration{
		newMigration("20260701120001", "create_users", "checksum-1"),
		newMigration("20260701120002", "create_posts", "new-checksum"),
		newMigration("20260701120004", "create_comments", "checksum-4"),
		newMigration("20260701120005", "create_tags", "checksum-5"),
	}

	records := []domain.VersionRecord{
		{
			Version:    "20260701120001",
			Name:       "create_users",
			Status:     domain.StatusApplied,
			Checksum:   "checksum-1",
			UpdatedAt:  updatedAt,
			DurationMS: 10,
		},
		{
			Version:    "20260701120002",
			Name:       "create_posts",
			Status:     domain.StatusApplied,
			Checksum:   "old-checksum",
			UpdatedAt:  updatedAt,
			DurationMS: 20,
		},
		{
			Version:    "20260701120003",
			Name:       "missing_file",
			Status:     domain.StatusApplied,
			Checksum:   "checksum-3",
			UpdatedAt:  updatedAt,
			DurationMS: 30,
		},
		{
			Version:      "20260701120005",
			Name:         "create_tags",
			Status:       domain.StatusFailed,
			Checksum:     "checksum-5",
			UpdatedAt:    updatedAt,
			DurationMS:   40,
			ErrorMessage: "boom",
		},
	}

	store := &fakeStore{
		recorder: recorder,
		all:      records,
	}
	source := &fakeSource{
		recorder:   recorder,
		migrations: migrations,
	}
	locker := &fakeLocker{recorder: recorder}

	engine := New(source, store, locker)

	rows, err := engine.Status(context.Background())
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}

	want := []statusSummary{
		{"20260701120001", "create_users", domain.StatusApplied},
		{"20260701120002", "create_posts", domain.StatusChanged},
		{"20260701120003", "missing_file", domain.StatusOrphaned},
		{"20260701120004", "create_comments", domain.StatusPending},
		{"20260701120005", "create_tags", domain.StatusFailed},
	}

	if !slices.Equal(statusSummaries(rows), want) {
		t.Fatalf("rows = %v, want %v", statusSummaries(rows), want)
	}

	wantCalls := []string{
		"source.all",
		"store.all_versions",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

func TestStatusConflictWithMissingHead(t *testing.T) {
	files := []domain.Migration{
		newMigration("20260101000000", "rollback", "a"),
		newMigration("20260101000001", "attempted", "b"),
		newMigration("20260101000002", "hotfix", "c"),
		newMigration("20260101000003", "other", "d"),
	}
	records := []domain.VersionRecord{
		{Version: files[0].Version, Status: domain.StatusRolledBack, Checksum: "a"},
		newAppliedRecord("20260101235959", "head", "x"),
	}
	events := map[string]audit.Event{files[1].Version: {Result: audit.Started}}
	rows := buildStatusRows(files, records, events)
	for i, want := range []string{"", "", "20260102000000", "20260102000001"} {
		c := rows[i].Conflict
		if c == nil || !errors.Is(c, ErrOutOfOrderMigration) || c.SuggestedVersion != want || c.OtherName != "head" {
			t.Errorf("row %d: %v, want suggestion %q", i, c, want)
		}
	}
	if c := rows[4].Conflict; c == nil || !errors.Is(c, ErrOrphanedMigration) || c.SuggestedVersion != "" {
		t.Fatalf("missing head: %v", c)
	}
}

func TestEngineDBVersionReturnsCurrentVersion(t *testing.T) {
	recorder := &callRecorder{}

	store := &fakeStore{
		recorder:  recorder,
		dbVersion: "20260701120002",
	}
	source := &fakeSource{recorder: recorder}
	locker := &fakeLocker{recorder: recorder}

	engine := New(source, store, locker)

	got, err := engine.DBVersion(context.Background())
	if err != nil {
		t.Fatalf("DBVersion() error = %v", err)
	}

	if got != "20260701120002" {
		t.Fatalf("version = %q, want %q", got, "20260701120002")
	}

	wantCalls := []string{
		"store.db_version",
	}

	if !slices.Equal(recorder.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", recorder.calls, wantCalls)
	}
}

type callRecorder struct {
	calls []string
}

func (r *callRecorder) add(call string) {
	r.calls = append(r.calls, call)
}

type fakeSource struct {
	recorder   *callRecorder
	migrations []domain.Migration
	err        error
}

func (s *fakeSource) All(ctx context.Context) ([]domain.Migration, error) {
	s.recorder.add("source.all")

	if s.err != nil {
		return nil, s.err
	}

	return s.migrations, nil
}

type fakeStore struct {
	lookup             TableLookup
	checkpoints        map[string]domain.Checkpoint
	unfinished         *audit.Event
	indexErr, checkErr error
	events             []audit.Event
	eventErr           map[string]error
	history            History
	recorder           *callRecorder
	applied            []domain.VersionRecord
	all                []domain.VersionRecord
	txStore            TxStore
	dbVersion          string

	dbVersionErr    error
	prepareErr      error
	allErr          error
	appliedErr      error
	withTxErr       error
	commitErr       error
	markFailedErr   error
	markFailedCalls int
}

func (s *fakeStore) BatchCheckpoints(context.Context) (map[string]domain.Checkpoint, error) {
	return s.checkpoints, nil
}
func (s *fakeStore) EnsureBatchTables(context.Context) error { return nil }

func (s *fakeStore) UnfinishedIndex(context.Context) (*audit.Event, error) {
	return s.unfinished, nil
}

func (s *fakeStore) ExecIndex(_ context.Context, m domain.Migration, d domain.Direction) error {
	s.recorder.add("index.exec:" + m.Version + ":" + string(d))
	return s.indexErr
}

func (s *fakeStore) CheckIndex(_ context.Context, m domain.Migration, d domain.Direction) error {
	s.recorder.add("index.check:" + m.Version + ":" + string(d))
	return s.checkErr
}

type statusSummary struct {
	version string
	name    string
	status  domain.Status
}

func statusSummaries(rows []domain.StatusRow) []statusSummary {
	summaries := make([]statusSummary, 0, len(rows))

	for _, row := range rows {
		summaries = append(summaries, statusSummary{
			version: row.Version,
			name:    row.Name,
			status:  row.Status,
		})
	}

	return summaries
}

func (s *fakeStore) WithPreview(_ context.Context, read func(History, TableLookup) error) error {
	s.recorder.add("store.read_history")
	if s.appliedErr != nil {
		return s.appliedErr
	}
	return read(s.history, s.lookup)
}

func (s *fakeStore) Prepare(context.Context) (Writer, error) {
	s.recorder.add("store.prepare")
	return s, s.prepareErr
}

func (s *fakeStore) PrepareResume(ctx context.Context) (Writer, error) {
	return s.Prepare(ctx)
}

func (s *fakeStore) VersionRecords(ctx context.Context) ([]domain.VersionRecord, error) {
	s.recorder.add("store.version_records")

	if s.appliedErr != nil {
		return nil, s.appliedErr
	}

	return s.applied, nil
}

func (s *fakeStore) AllVersions(ctx context.Context) ([]domain.VersionRecord, error) {
	s.recorder.add("store.all_versions")

	if s.allErr != nil {
		return nil, s.allErr
	}

	return s.all, nil
}

func (s *fakeStore) DBVersion(ctx context.Context) (string, error) {
	s.recorder.add("store.db_version")

	if s.dbVersionErr != nil {
		return "", s.dbVersionErr
	}

	return s.dbVersion, nil
}

func (s *fakeStore) StatusWithEvents(ctx context.Context) (History, []domain.VersionRecord, map[string]audit.Event, error) {
	return s.history, s.all, nil, s.allErr
}

func (s *fakeStore) AuditHistory(context.Context, audit.HistoryQuery) (audit.HistoryPage, error) {
	return audit.HistoryPage{Events: s.events}, s.allErr
}

func (s *fakeStore) AppendEvent(_ context.Context, event audit.Event) (audit.Event, error) {
	s.recorder.add("store.event:" + event.Result)
	if err := s.eventErr[event.Result]; err != nil {
		return audit.Event{}, err
	}
	s.events = append(s.events, event)
	return event, nil
}

func (s *fakeStore) WithTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	s.recorder.add("store.with_tx.begin")

	if s.withTxErr != nil {
		return s.withTxErr
	}

	if err := fn(ctx, s.txStore); err != nil {
		s.recorder.add("store.with_tx.rollback")
		return err
	}

	s.recorder.add("store.with_tx.commit")
	return s.commitErr
}

func (s *fakeStore) MarkFailed(
	ctx context.Context,
	migration domain.Migration,
	errorCode string,
	duration time.Duration,
) error {
	s.markFailedCalls++
	s.recorder.add("store.mark_failed:" + migration.Version)

	return s.markFailedErr
}

type fakeTxStore struct {
	batchExec func(*domain.Checkpoint) error
	batchSave func(domain.Checkpoint) error
	eventErr  error
	events    []audit.Event
	recorder  *callRecorder

	execErr                   error
	execErrByVersion          map[string]error
	execErrByVersionDirection map[string]error
	markAppliedErr            error
}

func (s *fakeTxStore) StartBatch(context.Context, domain.Migration, *domain.Checkpoint, domain.BatchOptions) error {
	return nil
}
func (s *fakeTxStore) ExecBatch(_ context.Context, _ domain.Migration, p *domain.Checkpoint, _ domain.BatchOptions) error {
	return s.batchExec(p)
}
func (s *fakeTxStore) SaveBatch(_ context.Context, p domain.Checkpoint, _ string, _ domain.BatchOptions, _ audit.Metadata) error {
	return s.batchSave(p)
}

func (s *fakeTxStore) AppendEvent(_ context.Context, event audit.Event) (audit.Event, error) {
	s.recorder.add("tx.event:" + event.Result)
	s.events = append(s.events, event)
	return event, s.eventErr
}

func (s *fakeTxStore) ExecMigration(
	ctx context.Context,
	migration domain.Migration,
	direction domain.Direction,
	_ domain.MigrationTimeouts,
) error {
	s.recorder.add("tx.exec:" + migration.Version + ":" + string(direction))

	if err, ok := s.execErrByVersionDirection[execKey(migration.Version, direction)]; ok {
		return err
	}

	if err, ok := s.execErrByVersion[migration.Version]; ok {
		return err
	}
	return s.execErr
}

func (s *fakeTxStore) MarkApplied(
	ctx context.Context,
	migration domain.Migration,
	duration time.Duration,
) error {
	s.recorder.add("tx.mark_applied:" + migration.Version)
	return s.markAppliedErr
}

func (s *fakeTxStore) MarkRolledBack(
	ctx context.Context,
	migration domain.Migration,
	duration time.Duration,
) error {
	s.recorder.add("tx.mark_rolled_back:" + migration.Version)
	return nil
}

type fakeLocker struct {
	recorder *callRecorder
	store    Store

	acquireErr error
	releaseErr error
}

func (l *fakeLocker) Acquire(ctx context.Context) (Store, func(context.Context) error, error) {
	l.recorder.add("lock.acquire")

	if l.acquireErr != nil {
		return nil, nil, l.acquireErr
	}

	return l.store, func(ctx context.Context) error {
		l.recorder.add("lock.release")
		return l.releaseErr
	}, nil
}

func execKey(version string, direction domain.Direction) string {
	return version + ":" + string(direction)
}
