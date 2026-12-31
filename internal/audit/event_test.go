package audit

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type dbError string

func (e dbError) Error() string    { return "private callback detail" }
func (e dbError) SQLState() string { return string(e) }

func TestAuditCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""}, {context.Canceled, "CANCELED"}, {context.DeadlineExceeded, "DEADLINE_EXCEEDED"},
		{fmt.Errorf("wrapped: %w", dbError("23505")), "23505"},
		{dbError("do not record"), "MIGRATION_ERROR"},
		{errors.Join(ErrOutcomeUnknown, context.Canceled), "OUTCOME_UNKNOWN"},
		{errors.New("secret"), "MIGRATION_ERROR"},
	} {
		if got := ErrorCode(tc.err); got != tc.want || SafeStoredCode(got) != tc.want {
			t.Errorf("got code %q, want %q", got, tc.want)
		}
	}
}

func TestMetadataValidation(t *testing.T) {
	for _, metadata := range []Metadata{
		{Actor: "password=secret"}, {Environment: "postgres://host"}, {GitSHA: "abcdefg"}, {TraceID: "trace\nline"},
	} {
		if _, err := metadata.Resolve(); err == nil {
			t.Fatal("accepted invalid label")
		}
	}
	m, err := (Metadata{Environment: "test", GitSHA: "123abcd", Actor: "ci-service", TraceID: "trace_01"}).Resolve()
	if err != nil || m.GitSHA != "123abcd" || m.HolgutVersion == "" {
		t.Fatalf("metadata: %+v, %v", m, err)
	}
}
