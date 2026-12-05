package store

import "testing"

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := Project{ID: "p1", Name: "Demo", CreatedAt: Now(), UpdatedAt: Now()}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	_ = s.PutSession(Session{ID: "s1", ProjectID: "p1", CreatedAt: Now()})
	a, _ := s.Append(Message{SessionID: "s1", Role: "user", Content: "hi", ClientID: "c1"})
	b, _ := s.Append(Message{SessionID: "s1", Role: "user", Content: "hi", ClientID: "c1"})
	if a.ID != b.ID || a.Seq != 1 {
		t.Fatal("clientMsgId not idempotent")
	}
	_, _ = s.Append(Message{SessionID: "s1", Role: "assistant", Content: "yo", RunID: "r1"})
	if err := s.SetFeedback("s1", "r1", "up"); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(dir)
	msgs, _ := s2.Messages("s1", 1)
	if len(msgs) != 1 || msgs[0].Feedback != "up" || msgs[0].Seq != 2 {
		t.Fatalf("%+v", msgs)
	}
	if _, err := s2.Session("other", "s1"); err != ErrNotFound {
		t.Fatal("session leaked across projects")
	}
	_ = s2.DeleteProject("p1")
	if len(s2.Projects()) != 0 || len(s2.Sessions("p1")) != 0 {
		t.Fatal("delete")
	}
}

func TestFollowUpQueueKeepsOrderSurvivesReopenAndDeliversOnce(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.QueueFollowUp(FollowUp{SessionID: "s1", Text: "a", ModelID: "cursor/auto", ClientID: "c1", ModelParams: []FollowUpParam{{ID: "effort", Value: "high"}}})
	if err != nil || a.ID == "" || a.CreatedAt == "" {
		t.Fatalf("%+v %v", a, err)
	}
	if again, _ := s.QueueFollowUp(FollowUp{SessionID: "s1", Text: "a2", ClientID: "c1"}); again.ID != a.ID {
		t.Fatal("a repeated clientMsgId queued twice")
	}
	b, _ := s.QueueFollowUp(FollowUp{SessionID: "s1", Text: "b"})
	other, _ := s.QueueFollowUp(FollowUp{SessionID: "s2", Text: "other chat"})
	if _, err := s.EditFollowUp("s1", b.ID, "b edited"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditFollowUp("s2", b.ID, "wrong chat"); err != ErrNotFound {
		t.Fatalf("edit across chats: %v", err)
	}

	s2, err := Open(dir) // a restart keeps the queue
	if err != nil {
		t.Fatal(err)
	}
	list := s2.FollowUps("s1")
	if len(list) != 2 || list[0].Text != "a" || list[1].Text != "b edited" || list[0].ModelParams[0].Value != "high" {
		t.Fatalf("%+v", list)
	}
	head, err := s2.TakeFollowUp("s1", "")
	if err != nil || head.ID != a.ID {
		t.Fatalf("%+v %v", head, err)
	}
	if _, err := s2.TakeFollowUp("s1", a.ID); err != ErrNotFound {
		t.Fatal("a message was taken twice")
	}
	if err := s2.RemoveFollowUp("s1", b.ID); err != nil || s2.HasFollowUps("s1") {
		t.Fatalf("remove: %v", err)
	}
	if !s2.HasFollowUps("s2") || s2.FollowUps("s2")[0].ID != other.ID {
		t.Fatal("another chat's queue was touched")
	}
	s2.ClearFollowUps("s2")
	if s2.HasFollowUps("s2") {
		t.Fatal("clear")
	}
	s3, _ := Open(dir)
	if s3.HasFollowUps("s1") || s3.HasFollowUps("s2") {
		t.Fatal("removed messages came back after a restart")
	}
}

func TestFollowUpQueueHasALimit(t *testing.T) {
	s, _ := Open(t.TempDir())
	for i := 0; i < MaxFollowUps; i++ {
		if _, err := s.QueueFollowUp(FollowUp{SessionID: "s", Text: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.QueueFollowUp(FollowUp{SessionID: "s", Text: "extra"}); err != ErrQueueFull {
		t.Fatalf("%v", err)
	}
}
