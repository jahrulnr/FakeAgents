package job_test

import (
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/clock"
	"github.com/jahrulnr/fakeagents/internal/job"
)

func testClock() *clock.Fake {
	return clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}

func TestImmediateCompletionOnFirstRead(t *testing.T) {
	store := job.NewStore(testClock(), 0, time.Hour, 10)
	created := store.Create("job-1", job.Spec{Kind: job.KindImage, Model: "fake-image", Content: []byte("png")})
	if created.Status != job.StatusPending || created.StatusDetail != "queued_at_provider" {
		t.Fatalf("initial snapshot = %+v", created)
	}
	entry, ok := store.Get("job-1")
	if !ok {
		t.Fatal("job missing")
	}
	if entry.Status != job.StatusCompleted || entry.Progress != 100 || entry.StatusDetail != "" {
		t.Fatalf("completed snapshot = %+v", entry)
	}
	if entry.ExpiresAt.IsZero() || !entry.ExpiresAt.Equal(entry.CreatedAt.Add(time.Hour)) {
		t.Fatalf("expires at = %v, created %v", entry.ExpiresAt, entry.CreatedAt)
	}
	if string(entry.Content) != "png" {
		t.Fatalf("content = %q", entry.Content)
	}
}

func TestStepDelayTransitions(t *testing.T) {
	clk := testClock()
	store := job.NewStore(clk, 100*time.Millisecond, time.Hour, 10)
	store.Create("job-1", job.Spec{Kind: job.KindVideo, Model: "fake-video"})

	entry, _ := store.Get("job-1")
	if entry.Status != job.StatusPending || entry.Progress != 0 || entry.StatusDetail != "queued_at_provider" {
		t.Fatalf("pending snapshot = %+v", entry)
	}
	clk.Advance(100 * time.Millisecond)
	entry, _ = store.Get("job-1")
	if entry.Status != job.StatusInProgress || entry.Progress != 50 || entry.StatusDetail != "generating" {
		t.Fatalf("in-progress snapshot = %+v", entry)
	}
	clk.Advance(100 * time.Millisecond)
	entry, _ = store.Get("job-1")
	if entry.Status != job.StatusCompleted || entry.Progress != 100 {
		t.Fatalf("completed snapshot = %+v", entry)
	}
}

func TestFailureScript(t *testing.T) {
	clk := testClock()
	store := job.NewStore(clk, time.Second, time.Hour, 10)
	store.Create("job-1", job.Spec{
		Kind: job.KindVideo, Model: "fake-video",
		States: []string{job.StatusPending, job.StatusFailed}, Error: "provider rejected prompt",
		Progress: []float64{10, 20},
	})
	clk.Advance(time.Second)
	entry, _ := store.Get("job-1")
	if entry.Status != job.StatusFailed || entry.Error != "provider rejected prompt" || entry.Progress != 20 {
		t.Fatalf("failed snapshot = %+v", entry)
	}
	if !entry.ExpiresAt.IsZero() {
		t.Fatalf("failed job must not expire as completed media: %+v", entry)
	}
}

func TestExpiry(t *testing.T) {
	clk := testClock()
	store := job.NewStore(clk, 0, time.Millisecond, 10)
	store.Create("job-1", job.Spec{Kind: job.KindImage, Model: "fake-image", URLs: []string{"u"}})
	entry, _ := store.Get("job-1")
	if entry.Status != job.StatusCompleted {
		t.Fatalf("first completed read = %+v", entry)
	}
	clk.Advance(2 * time.Millisecond)
	entry, _ = store.Get("job-1")
	if entry.Status != job.StatusExpired || len(entry.URLs) != 1 {
		t.Fatalf("expired snapshot = %+v", entry)
	}
}

func TestSpecExpiresInOverridesStoreDefault(t *testing.T) {
	clk := testClock()
	store := job.NewStore(clk, 0, time.Hour, 10)
	store.Create("job-1", job.Spec{Kind: job.KindImage, ExpiresIn: time.Minute})
	entry, _ := store.Get("job-1")
	if !entry.ExpiresAt.Equal(entry.CreatedAt.Add(time.Minute)) {
		t.Fatalf("expires at = %v", entry.ExpiresAt)
	}
}

func TestMaxEntriesEvictsOldest(t *testing.T) {
	store := job.NewStore(testClock(), 0, time.Hour, 2)
	store.Create("job-1", job.Spec{})
	store.Create("job-2", job.Spec{})
	store.Create("job-3", job.Spec{})
	if _, ok := store.Get("job-1"); ok {
		t.Fatal("oldest job was not evicted")
	}
	if _, ok := store.Get("job-2"); !ok {
		t.Fatal("job-2 should remain")
	}
	if _, ok := store.Get("job-3"); !ok {
		t.Fatal("job-3 should remain")
	}
}

func TestReset(t *testing.T) {
	store := job.NewStore(testClock(), 0, time.Hour, 2)
	store.Create("job-1", job.Spec{})
	store.Reset()
	if _, ok := store.Get("job-1"); ok {
		t.Fatal("job survived reset")
	}
}

func TestSnapshotsAreCopied(t *testing.T) {
	store := job.NewStore(testClock(), 0, time.Hour, 2)
	content := []byte("abc")
	urls := []string{"u"}
	usage := map[string]any{"cost": 0}
	store.Create("job-1", job.Spec{Content: content, URLs: urls, Usage: usage})
	content[0] = 'x'
	urls[0] = "changed"
	usage["cost"] = 1
	entry, _ := store.Get("job-1")
	if string(entry.Content) != "abc" || entry.URLs[0] != "u" || entry.Usage["cost"] != 0 {
		t.Fatalf("snapshot aliases input: %+v", entry)
	}
	entry.Content[0] = 'z'
	entry.URLs[0] = "changed"
	entry.Usage["cost"] = 2
	again, _ := store.Get("job-1")
	if string(again.Content) != "abc" || again.URLs[0] != "u" || again.Usage["cost"] != 0 {
		t.Fatalf("snapshot aliases output: %+v", again)
	}
}
