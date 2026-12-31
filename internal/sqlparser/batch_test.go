package sqlparser

import (
	"errors"
	"strings"
	"testing"
)

func TestBatchGrammar(t *testing.T) {
	const header = "-- +holgut Batch items id\n"
	const up = "UPDATE items SET copy = lower(original) WHERE id = ANY($1::bigint[]);"
	const down = "UPDATE items SET copy = NULL WHERE id = ANY($1::bigint[]);"
	const body = "-- +holgut Up\n" + up + "\n-- +holgut Down\n" + down
	sections, err := Parse(header + body)
	if err != nil || sections.Batch == nil || sections.Batch.Table != "items" || sections.Batch.Key != "id" || sections.Up != up || sections.Down != down {
		t.Fatalf("sections: %+v, %v", sections, err)
	}
	for name, file := range map[string]string{
		"case typo":       "-- +holgut batch items id\n" + body,
		"dependency typo": "-- +holgut requiresbatch 20261231120000\n" + body,
		"multiple":        header + header + body,
		"index":           header + "-- +holgut NoTransaction\n" + body,
		"late":            body + "\n" + header,
		"missing key":     "-- +holgut Batch items\n" + body,
		"qualified":       "-- +holgut Batch public.items id\n" + body,
		"metadata":        "-- +holgut Batch holgut_batch_progress id\n" + body,
		"different table": header + strings.Replace(body, "UPDATE items", "UPDATE other", 1),
		"different key":   header + strings.Replace(body, "WHERE id", "WHERE other", 1),
		"key update":      header + strings.Replace(body, "copy =", "id =", 1),
		"wrong parameter": header + strings.Replace(body, "$1", "$2", 1),
		"bypass":          header + strings.Replace(body, ";", " OR true;", 1),
		"unicode":         header + strings.Replace(body, "items", "item\u017f", 1),
		"unbounded down":  header + strings.Replace(body, down, "UPDATE items SET copy = NULL", 1),
		"extra statement": header + body + "\nDELETE FROM items",
		"invalid version": "-- +holgut RequiresBatch 123\n" + body,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(file); !errors.Is(err, ErrInvalidFormat) {
				t.Fatalf("Parse(): %v", err)
			}
		})
	}
}
