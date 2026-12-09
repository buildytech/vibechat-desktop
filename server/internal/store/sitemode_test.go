package store

import "testing"

func TestSiteModeRecord(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutSiteMode("nope", SiteMode{Mode: SiteModeHeadless}); err != ErrNotFound {
		t.Fatalf("unknown project: %v", err)
	}
	if err := s.PutProject(Project{ID: "p1", Name: "x", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got := s.SiteMode("p1"); got.Mode != SiteModeFull || got.Headless() || got.AdminDisabled {
		t.Fatalf("default: %+v", got)
	}
	if err := s.PutSiteMode("p1", SiteMode{Mode: "nope"}); err == nil {
		t.Fatal("bad mode stored")
	}
	if err := s.PutSiteMode("p1", SiteMode{Mode: SiteModeHeadless, Preset: "blog"}); err != nil {
		t.Fatal(err)
	}
	// A managed rollback rewrites managed.json; the mode is kept apart.
	_ = s.PutManaged("p1", Managed{State: ManagedOff})
	if got := s.SiteMode("p1"); !got.Headless() || got.Preset != "blog" {
		t.Fatalf("headless: %+v", got)
	}
	if err := s.PutSiteMode("p1", SiteMode{Mode: SiteModeFull, AdminDisabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := s.SiteMode("p1"); got.Headless() || !got.AdminDisabled {
		t.Fatalf("admin off: %+v", got)
	}
	if err := s.DeleteProject("p1"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.loadSiteModes(); len(m) != 0 {
		t.Fatalf("left after delete: %v", m)
	}
}
