package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDomainsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutDomain("nope", Domain{Host: "a.example"}); err != ErrNotFound {
		t.Fatalf("unknown project: %v", err)
	}
	p := Project{ID: "p1", Name: "Site", CreatedAt: Now(), UpdatedAt: Now()}
	if err := s.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDomain(p.ID, Domain{Host: "blog.example.org", Token: "t", Status: DomainPending}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSite(p.ID, Site{Published: true, Host: "blog.example.org"}); err != nil {
		t.Fatal(err)
	}
	ds, sites := s.Domains()
	if ds[p.ID].Host != "blog.example.org" || !sites[p.ID].Published {
		t.Fatalf("got %+v %+v", ds, sites)
	}
	if st, err := os.Stat(filepath.Join(dir, "domains.json")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st, err)
	}
	if err := s.PutSite(p.ID, Site{}); err != nil {
		t.Fatal(err)
	}
	if _, sites = s.Domains(); len(sites) != 0 {
		t.Fatalf("site not removed: %+v", sites)
	}
	if err := s.DropDomain(p.ID); err != nil {
		t.Fatal(err)
	}
	if ds, _ = s.Domains(); len(ds) != 0 {
		t.Fatalf("domain not removed: %+v", ds)
	}
}
