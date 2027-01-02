package acp

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jahrulnr/fakeagents/internal/clock"
	"github.com/jahrulnr/fakeagents/internal/config"
)

// Kinds of record in a session file.
const (
	recordSession = "session"
	recordUpdate  = "update"
	recordState   = "state"
)

// record is one line of a session file, <dir>/<sessionId>.jsonl. The first
// line is the session; the lines after it are the updates a replay sends, and
// the settings a client changed.
type record struct {
	Type string `json:"type"`

	SessionID             string   `json:"sessionId,omitempty"`
	Cwd                   string   `json:"cwd,omitempty"`
	Title                 string   `json:"title,omitempty"`
	UpdatedAt             string   `json:"updatedAt,omitempty"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`

	At     string         `json:"at,omitempty"`
	Update map[string]any `json:"update,omitempty"`

	Mode   string `json:"mode,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// keptSession is one session as the store holds it. damaged is set when its
// file has a line that cannot be read; the session is still listed then, as
// agents that list from an index do, and only opening it fails.
type keptSession struct {
	id        string
	cwd       string
	title     string
	updatedAt time.Time
	dirs      []string
	updates   []map[string]any
	state     record
	damaged   error
}

var (
	errNotKept = errors.New("session not kept")
	// keptID is what a session id may look like, so an id from the client
	// never reaches outside the folder.
	keptID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)
)

const keptExt = ".jsonl"

// sessionStore keeps sessions in a folder, or in memory without one. Several
// agent processes may share a folder: every record is one append.
type sessionStore struct {
	dir   string
	clock clock.Clock

	mu   sync.Mutex
	mem  map[string][]record // without a dir
	made map[string]*keptSession
}

// newSessionStore returns nil when the configuration keeps no sessions.
func newSessionStore(cfg *config.Config, clk clock.Clock) *sessionStore {
	if cfg == nil || !cfg.Providers.ACP.Sessions.On() {
		return nil
	}
	s := &sessionStore{
		dir:   strings.TrimSpace(cfg.Providers.ACP.Sessions.Dir),
		clock: clk,
		mem:   make(map[string][]record),
		made:  make(map[string]*keptSession),
	}
	now := clk.Now()
	for i := range cfg.Providers.ACP.Sessions.Generated {
		made := madeSession(i, now)
		s.made[made.id] = made
	}
	return s
}

// madeSession invents the i-th past session, for a list that is long without a
// folder that is full.
func madeSession(i int, now time.Time) *keptSession {
	n := i + 1
	id := fmt.Sprintf("acp-generated-%06d", n)
	return &keptSession{
		id:        id,
		cwd:       fmt.Sprintf("/fakeagents/project-%d", i%7+1),
		title:     fmt.Sprintf("Generated session %d", n),
		updatedAt: now.Add(-time.Duration(n) * time.Hour),
		updates: []map[string]any{
			textUpdate(updateUserChunk, id+"-user", fmt.Sprintf("Generated question %d", n)),
			textUpdate(updateMessageChunk, id+"-agent", fmt.Sprintf("Generated answer %d", n)),
		},
	}
}

func textUpdate(kind, messageID, text string) map[string]any {
	return map[string]any{
		"sessionUpdate": kind,
		"messageId":     messageID,
		"content":       map[string]any{"type": "text", "text": text},
	}
}

func (s *sessionStore) path(id string) string { return filepath.Join(s.dir, id+keptExt) }

// append adds records to a session. The first ones create it, under head.
func (s *sessionStore) append(head record, records ...record) error {
	id := head.SessionID
	if !keptID.MatchString(id) {
		return fmt.Errorf("session id %q cannot be kept", id)
	}
	now := s.clock.Now().UTC().Format(time.RFC3339Nano)
	for i := range records {
		records[i].At = now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasLocked(id) {
		first := []record{head}
		if made := s.made[id]; made != nil {
			for _, update := range made.updates {
				first = append(first, record{Type: recordUpdate, At: made.updatedAt.UTC().Format(time.RFC3339Nano), Update: update})
			}
		}
		records = append(first, records...)
	}
	if s.dir == "" {
		s.mem[id] = append(s.mem[id], records...)
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path(id), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(buf.Bytes())
	return errors.Join(err, f.Close())
}

func (s *sessionStore) hasLocked(id string) bool {
	if s.dir == "" {
		return len(s.mem[id]) > 0
	}
	_, err := os.Stat(s.path(id))
	return err == nil
}

// has reports whether the session was written at least once.
func (s *sessionStore) has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return keptID.MatchString(id) && s.hasLocked(id)
}

// load returns one session, errNotKept when there is none.
func (s *sessionStore) load(id string) (*keptSession, error) {
	if !keptID.MatchString(id) {
		return nil, errNotKept
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(id)
}

func (s *sessionStore) loadLocked(id string) (*keptSession, error) {
	if s.hasLocked(id) {
		if s.dir == "" {
			return sessionOf(id, s.mem[id]), nil
		}
		return readSession(id, s.path(id))
	}
	if made := s.made[id]; made != nil {
		return made, nil
	}
	return nil, errNotKept
}

// repair drops what a killed writer left of its last line, so the next append
// starts a line of its own. Reading already ignores such a rest.
func (s *sessionStore) repair(id string) error {
	if s.dir == "" || !s.has(id) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.path(id))
	if err != nil || len(raw) == 0 || raw[len(raw)-1] == '\n' {
		return err
	}
	cut := bytes.LastIndexByte(raw, '\n') + 1
	if json.Valid(raw[cut:]) {
		f, err := os.OpenFile(s.path(id), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString("\n")
		return errors.Join(err, f.Close())
	}
	return os.Truncate(s.path(id), int64(cut))
}

// all returns every kept session in the order the configuration names.
func (s *sessionStore) all(order string) ([]*keptSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]bool, len(s.made))
	for id := range s.made {
		ids[id] = true
	}
	for id := range s.mem {
		ids[id] = true
	}
	if s.dir != "" {
		entries, err := os.ReadDir(s.dir)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, entry := range entries {
			if id, ok := strings.CutSuffix(entry.Name(), keptExt); ok && !entry.IsDir() && keptID.MatchString(id) {
				ids[id] = true
			}
		}
	}
	out := make([]*keptSession, 0, len(ids))
	for id := range ids {
		kept, err := s.loadLocked(id)
		if errors.Is(err, errNotKept) || os.IsNotExist(err) {
			continue // deleted by another process meanwhile
		}
		if err != nil {
			return nil, err
		}
		if kept.cwd == "" {
			continue // not a session file, or one that lost its first line
		}
		out = append(out, kept)
	}
	slices.SortFunc(out, func(a, b *keptSession) int {
		byID := strings.Compare(a.id, b.id)
		switch order {
		case "oldest":
			return cmp.Or(a.updatedAt.Compare(b.updatedAt), byID)
		case "shuffled":
			return cmp.Or(cmp.Compare(mixed(a.id), mixed(b.id)), byID)
		default:
			return cmp.Or(b.updatedAt.Compare(a.updatedAt), byID)
		}
	})
	return out, nil
}

// mixed gives an id a place that follows neither its name nor its age, and is
// the same in every run.
func mixed(id string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return h.Sum32()
}

// remove forgets a session and reports whether there was one.
func (s *sessionStore) remove(id string) (bool, error) {
	if !keptID.MatchString(id) {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := s.hasLocked(id) || s.made[id] != nil
	delete(s.mem, id)
	delete(s.made, id)
	if s.dir != "" {
		if err := os.Remove(s.path(id)); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	return found, nil
}

func readSession(id, path string) (*keptSession, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []record
	var damaged error
	lines := bytes.Split(raw, []byte("\n"))
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			if i < len(lines)-1 {
				damaged = errors.Join(damaged, fmt.Errorf("line %d: %w", i+1, err))
			}
			continue
		}
		records = append(records, r)
	}
	kept := sessionOf(id, records)
	kept.damaged = damaged
	if kept.updatedAt.IsZero() {
		if info, err := os.Stat(path); err == nil {
			kept.updatedAt = info.ModTime()
		}
	}
	return kept, nil
}

// sessionOf puts the records of one session together. The last activity is
// the last dated update; a hand-written file may date its session instead.
func sessionOf(id string, records []record) *keptSession {
	kept := &keptSession{id: id}
	for _, r := range records {
		switch r.Type {
		case recordSession:
			kept.cwd, kept.title, kept.dirs = r.Cwd, r.Title, r.AdditionalDirectories
			kept.updatedAt, _ = time.Parse(time.RFC3339, r.UpdatedAt)
		case recordState:
			kept.state = r
		case recordUpdate:
			if r.Update == nil {
				continue
			}
			kept.updates = append(kept.updates, r.Update)
			if at, err := time.Parse(time.RFC3339, r.At); err == nil {
				kept.updatedAt = at
			}
			if kept.title == "" && r.Update["sessionUpdate"] == updateUserChunk {
				kept.title = titleOf(r.Update)
			}
		}
	}
	return kept
}

// maxTitle is how many characters of a first prompt become the title.
const maxTitle = 80

func titleOf(update map[string]any) string {
	title := []rune(strings.Join(strings.Fields(updateText(update)), " "))
	if len(title) > maxTitle {
		return strings.TrimSpace(string(title[:maxTitle-1])) + "…"
	}
	return string(title)
}

// updateText is the text of a message update, "" for any other.
func updateText(update map[string]any) string {
	content, _ := update["content"].(map[string]any)
	text, _ := content["text"].(string)
	return text
}
