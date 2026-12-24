package history

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A null account or session in a stored line decodes to a nil pointer; the rest of the line counts.
func TestNullEntriesInAStoredLineAreDropped(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour).Format(time.RFC3339)
	lines := fmt.Sprintf(`{"t":%q,"accounts":{"a.json":null,"b.json":{"models":{"m":{"requests":2}}}},"sessions":{"s1":null,"s2":{"accounts":{"b.json":{"requests":2}}}}}`, at) + "\n" +
		fmt.Sprintf(`{"t":%q,"accounts":{"b.json":null}}`, now.Add(-55*time.Minute).Format(time.RFC3339)) + "\nnull\n"
	if err := os.WriteFile(filepath.Join(dir, now.Format(dateLayout)+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewRecorder(dir)
	s := r.SessionsFor(now, map[string]bool{"a.json": true}, map[string]bool{"a.json": true, "b.json": true})
	if s.FiveHour.Total.Requests != 2 || len(s.FiveHour.AllRoots) != 1 || s.FiveHour.AllRoots[0].ID != "s2" {
		t.Fatalf("what is not null counts: %+v", s.FiveHour)
	}
	if _, err := r.Query("24h", now); err != nil {
		t.Fatal(err)
	}
	r.WindowShare(now)
}
