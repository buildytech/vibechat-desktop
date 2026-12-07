package store

import "testing"

func TestSetManagedStopped(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutProject(Project{ID: "p1", Name: "Demo", CreatedAt: Now(), UpdatedAt: Now()}); err != nil {
		t.Fatal(err)
	}
	// No record: nothing is created.
	if err := s.SetManagedStopped("p1", true); err != nil {
		t.Fatal(err)
	}
	if m := s.Managed("p1"); m.State != ManagedOff {
		t.Fatalf("a record appeared: %+v", m)
	}
	if err := s.PutManaged("p1", Managed{State: ManagedOn, Locale: "en"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetManagedStopped("p1", true); err != nil {
		t.Fatal(err)
	}
	m := s.Managed("p1")
	if !m.Stopped || m.State != ManagedOn || m.Locale != "en" {
		t.Fatalf("%+v", m)
	}
	s2, _ := Open(s.dir)
	if m := s2.Managed("p1"); !m.Stopped {
		t.Fatalf("not persisted: %+v", m)
	}
	if err := s.SetManagedStopped("p1", false); err != nil {
		t.Fatal(err)
	}
	if m := s.Managed("p1"); m.Stopped {
		t.Fatalf("%+v", m)
	}
}
