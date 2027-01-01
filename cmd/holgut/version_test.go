package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionCommand(t *testing.T) {
	for _, command := range []string{"version", "--version"} {
		var out, diag bytes.Buffer
		a := newTestApp(&out, &diag)
		a.lookupEnv = func(string) (string, bool) {
			t.Fatal("version tried to read configuration")
			return "", false
		}
		if code := a.run(t.Context(), []string{command}); code != exitSuccess ||
			diag.Len() != 0 || strings.TrimSpace(out.String()) == "" || strings.Count(out.String(), "\n") != 1 {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", command, code, out.String(), diag.String())
		}
		out.Reset()
		if code := a.run(t.Context(), []string{command, "extra"}); code != exitUsage || out.Len() != 0 || diag.Len() == 0 {
			t.Fatalf("extra arguments: exit=%d stdout=%q stderr=%q", code, out.String(), diag.String())
		}
	}
}
