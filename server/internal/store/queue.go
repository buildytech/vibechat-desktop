package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// FollowUp is a message the user wrote while the agent of a chat was working: it waits here, in order, and the host
// delivers it as the next turn of the same chat when the run ends (ADR 0010). Only text is queued.
type FollowUp struct {
	ID          string          `json:"id"`
	SessionID   string          `json:"sessionId"`
	Text        string          `json:"text"`
	ModelID     string          `json:"modelId"`
	ModelParams []FollowUpParam `json:"modelParams,omitempty"`
	ClientID    string          `json:"clientMsgId,omitempty"`
	CreatedAt   string          `json:"createdAt"`
	UpdatedAt   string          `json:"updatedAt,omitempty"`
}

// FollowUpParam is one chosen model parameter of a queued message.
type FollowUpParam struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// MaxFollowUps is how many messages may wait in one chat.
const MaxFollowUps = 10

// ErrQueueFull is a chat that already holds MaxFollowUps messages.
var ErrQueueFull = errors.New("the follow-up queue is full")

func (s *Store) queueFile() string { return filepath.Join(s.dir, "followups.json") }

// loadQueue reads followups.json once (callers hold s.mu).
func (s *Store) loadQueue() error {
	if s.queue != nil {
		return nil
	}
	s.queue = map[string][]FollowUp{}
	raw, err := os.ReadFile(s.queueFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &s.queue)
}

func (s *Store) saveQueue() error {
	for sid, list := range s.queue {
		if len(list) == 0 {
			delete(s.queue, sid)
		}
	}
	raw, err := json.MarshalIndent(s.queue, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.queueFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.queueFile())
}

// FollowUps lists the queued messages of a chat, oldest first.
func (s *Store) FollowUps(sid string) []FollowUp {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadQueue() != nil {
		return []FollowUp{}
	}
	return append([]FollowUp{}, s.queue[sid]...)
}

// QueueFollowUp appends f (id and times assigned). A repeated clientMsgId returns the message queued before.
func (s *Store) QueueFollowUp(f FollowUp) (FollowUp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadQueue(); err != nil {
		return f, err
	}
	list := s.queue[f.SessionID]
	for _, x := range list {
		if f.ClientID != "" && x.ClientID == f.ClientID {
			return x, nil
		}
	}
	if len(list) >= MaxFollowUps {
		return f, ErrQueueFull
	}
	if f.ID == "" {
		f.ID = NewID()
	}
	if f.CreatedAt == "" {
		f.CreatedAt = Now()
	}
	s.queue[f.SessionID] = append(list, f)
	return f, s.saveQueue()
}

// EditFollowUp replaces the text of a queued message; ErrNotFound once it was delivered or removed.
func (s *Store) EditFollowUp(sid, id, text string) (FollowUp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadQueue(); err != nil {
		return FollowUp{}, err
	}
	list := s.queue[sid]
	for i := range list {
		if list[i].ID == id {
			list[i].Text, list[i].UpdatedAt = text, Now()
			return list[i], s.saveQueue()
		}
	}
	return FollowUp{}, ErrNotFound
}

// RemoveFollowUp drops a queued message; ErrNotFound once it was delivered or removed.
func (s *Store) RemoveFollowUp(sid, id string) error {
	_, err := s.TakeFollowUp(sid, id)
	return err
}

// TakeFollowUp removes and returns a queued message: the oldest when id is empty, else the one with that id. It is the
// only way a message leaves the queue for delivery, so a message is delivered at most once.
func (s *Store) TakeFollowUp(sid, id string) (FollowUp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadQueue(); err != nil {
		return FollowUp{}, err
	}
	list := s.queue[sid]
	for i := range list {
		if id == "" || list[i].ID == id {
			f := list[i]
			s.queue[sid] = append(append([]FollowUp{}, list[:i]...), list[i+1:]...)
			return f, s.saveQueue()
		}
	}
	return FollowUp{}, ErrNotFound
}

// ClearFollowUps drops every queued message of a chat (the chat was deleted).
func (s *Store) ClearFollowUps(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadQueue() != nil || len(s.queue[sid]) == 0 {
		return
	}
	delete(s.queue, sid)
	_ = s.saveQueue()
}

// HasFollowUps reports whether the queue of sid is not empty.
func (s *Store) HasFollowUps(sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadQueue() == nil && len(s.queue[sid]) > 0
}
