package history

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var damageNow = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func requestsOfDay(t *testing.T, r *Recorder) (int64, int) {
	t.Helper()
	slots, skipped := r.readSlots(damageNow.Add(-12*time.Hour), damageNow.Add(time.Hour))
	var n int64
	for _, s := range slots {
		for _, a := range s.Accounts {
			for _, m := range a.Models {
				n += m.Requests
			}
		}
	}
	return n, skipped
}

// A write cut short by a full disk leaves a line without its end. The next slot must start on a
// line of its own.
func TestATornLineDoesNotSwallowTheNextSlot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, damageNow.Format(dateLayout)+".jsonl")
	if err := os.WriteFile(path, []byte(`{"t":"2026-10-03T10:00:00Z","accou`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewRecorder(dir)
	r.AddTraffic(damageNow, src("a.json", "m", "s", ""), tok(3, 1, 1))
	if err := r.Flush(damageNow.Add(SlotLength)); err != nil {
		t.Fatal(err)
	}
	if n, skipped := requestsOfDay(t, NewRecorder(dir)); n != 3 || skipped != 1 {
		t.Fatalf("requests %d, skipped lines %d", n, skipped)
	}
}

// A day holds 288 slots; restarts add a few. A file with far more lines is not read whole.
func TestTheLinesOfADayAreBounded(t *testing.T) {
	dir := t.TempDir()
	line := fmt.Sprintf(`{"t":%q,"accounts":{"a.json":{"models":{"m":{"requests":1}}}}}`, damageNow.Add(-time.Hour).Format(time.RFC3339))
	body := strings.Repeat(line+"\n", maxDayLines+10)
	if err := os.WriteFile(filepath.Join(dir, damageNow.Format(dateLayout)+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, skipped := requestsOfDay(t, NewRecorder(dir)); n != maxDayLines || skipped != 10 {
		t.Fatalf("requests %d, skipped lines %d", n, skipped)
	}
}
