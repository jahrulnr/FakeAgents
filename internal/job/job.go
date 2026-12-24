// Package job stores asynchronous media generation state. It is deliberately a
// leaf package: providers decide the wire shape, this package only owns time
// based lifecycle transitions.
package job

import (
	"maps"
	"sync"
	"time"

	"github.com/jahrulnr/fakeagents/internal/clock"
)

// Kind identifies the media family that owns a job.
type Kind string

const (
	KindImage  Kind = "image"
	KindVideo  Kind = "video"
	KindSpeech Kind = "speech"
)

// Job lifecycle statuses.
const (
	StatusPending    = "pending"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
	StatusExpired    = "expired"
)

var defaultStates = []string{StatusPending, StatusInProgress, StatusCompleted}

// Spec describes one scripted asynchronous job.
type Spec struct {
	Kind        Kind
	Model       string
	States      []string
	Error       string
	Progress    []float64
	URLs        []string
	MediaType   string
	Usage       map[string]any
	Content     []byte
	ContentType string
	ExpiresIn   time.Duration
	// Meta is provider-owned data carried along with the job.
	Meta map[string]any
}

// Entry is a consistent snapshot of one job. Content is the stored fixture and
// remains in the snapshot even before completion; providers decide whether it
// may be served.
type Entry struct {
	ID           string
	Kind         string
	Model        string
	Status       string
	StatusDetail string
	Progress     float64
	URLs         []string
	MediaType    string
	ContentType  string
	Usage        map[string]any
	Error        string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	Content      []byte
	Meta         map[string]any
}

type record struct {
	spec      Spec
	createdAt time.Time
	expiresAt time.Time
}

// Store is a thread-safe in-memory job store.
type Store struct {
	clk        clock.Clock
	stepDelay  time.Duration
	expiresIn  time.Duration
	maxEntries int

	mu      sync.Mutex
	entries map[string]*record
	order   []string
}

// NewStore builds a job store. A zero or negative step delay means jobs reach
// their final scripted state on the first read after creation.
func NewStore(clk clock.Clock, stepDelay, expiresIn time.Duration, maxEntries int) *Store {
	if clk == nil {
		clk = clock.Real{}
	}
	return &Store{
		clk: clk, stepDelay: stepDelay, expiresIn: expiresIn, maxEntries: maxEntries,
		entries: map[string]*record{},
	}
}

// Create stores a job and returns its initial, pre-transition snapshot.
func (s *Store) Create(id string, spec Spec) Entry {
	if len(spec.States) == 0 {
		spec.States = append([]string(nil), defaultStates...)
	} else {
		spec.States = append([]string(nil), spec.States...)
	}
	spec.Progress = append([]float64(nil), spec.Progress...)
	spec.URLs = append([]string(nil), spec.URLs...)
	spec.Content = append([]byte(nil), spec.Content...)
	spec.Usage = cloneUsage(spec.Usage)
	spec.Meta = cloneUsage(spec.Meta)

	s.mu.Lock()
	if _, exists := s.entries[id]; !exists {
		s.order = append(s.order, id)
	}
	s.entries[id] = &record{spec: spec, createdAt: s.clk.Now()}
	if s.maxEntries > 0 {
		for len(s.order) > s.maxEntries {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.entries, oldest)
		}
	}
	entry := s.snapshotLocked(id, s.entries[id], 0, false)
	s.mu.Unlock()
	return entry
}

// Get advances time-based state and returns a consistent snapshot.
func (s *Store) Get(id string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.entries[id]
	if !ok {
		return Entry{}, false
	}
	now := s.clk.Now()
	elapsed := now.Sub(rec.createdAt)
	index := len(rec.spec.States) - 1
	if s.stepDelay > 0 {
		index = int(elapsed / s.stepDelay)
		if index >= len(rec.spec.States) {
			index = len(rec.spec.States) - 1
		}
		if index < 0 {
			index = 0
		}
	}
	if rec.spec.States[index] == StatusCompleted && rec.expiresAt.IsZero() {
		expiresIn := rec.spec.ExpiresIn
		if expiresIn == 0 {
			expiresIn = s.expiresIn
		}
		rec.expiresAt = now.Add(expiresIn)
	}
	return s.snapshotLocked(id, rec, index, true), true
}

// Expire ends a completed job's media lifetime now, as if the client had asked
// the provider to delete it. It does nothing to a job still running.
func (s *Store) Expire(id string) {
	entry, ok := s.Get(id)
	if !ok || entry.Status != StatusCompleted {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec, ok := s.entries[id]; ok {
		rec.expiresAt = s.clk.Now().Add(-time.Nanosecond)
	}
}

// Reset removes every job.
func (s *Store) Reset() {
	s.mu.Lock()
	s.entries = map[string]*record{}
	s.order = nil
	s.mu.Unlock()
}

func (s *Store) snapshotLocked(id string, rec *record, index int, deriveExpiry bool) Entry {
	status := rec.spec.States[index]
	progress := 0.0
	if index < len(rec.spec.Progress) {
		progress = rec.spec.Progress[index]
	} else {
		switch status {
		case StatusInProgress:
			progress = 50
		case StatusCompleted:
			progress = 100
		}
	}
	detail := ""
	switch status {
	case StatusPending:
		detail = "queued_at_provider"
	case StatusInProgress:
		detail = "generating"
	}
	if deriveExpiry && status == StatusCompleted && !rec.expiresAt.IsZero() && rec.expiresAt.Before(s.clk.Now()) {
		status = StatusExpired
	}
	errorText := ""
	if status == StatusFailed {
		errorText = rec.spec.Error
	}
	return Entry{
		ID: id, Kind: string(rec.spec.Kind), Model: rec.spec.Model,
		Status: status, StatusDetail: detail, Progress: progress,
		URLs: append([]string(nil), rec.spec.URLs...), MediaType: rec.spec.MediaType,
		ContentType: rec.spec.ContentType, Usage: cloneUsage(rec.spec.Usage), Error: errorText,
		CreatedAt: rec.createdAt, ExpiresAt: rec.expiresAt,
		Content: append([]byte(nil), rec.spec.Content...), Meta: cloneUsage(rec.spec.Meta),
	}
}

func cloneUsage(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}
