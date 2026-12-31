package domain

import (
	"strings"
	"testing"
)

func TestNextVersion(t *testing.T) {
	for input, want := range map[string]string{
		"20240228235959": "20240229000000",
		"20260228235959": "20260301000000",
		"20261231235959": "20270101000000",
		"20260229000000": "",
		"99991231235959": "",
		"00000000000001": "",
		"not-a-date":     "",
	} {
		if got := NextVersion(input); got != want {
			t.Errorf("NextVersion(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestConflictOnlyDisplaysValidChecksums(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	record := VersionRecord{Version: "20260101000000", Name: "users\nedited", Checksum: strings.Repeat("x", 64)}
	c := HistoryConflict(record, Migration{Version: record.Version, Name: "accounts", Checksum: sum})
	if msg := c.Error(); strings.Contains(msg, "\n") || strings.Contains(msg, record.Checksum) || !strings.Contains(msg, "sha256="+sum) {
		t.Fatalf("unexpected diagnostic: %q", msg)
	}
}
