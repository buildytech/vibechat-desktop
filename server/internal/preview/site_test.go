package preview

import "testing"

func TestSameSiteAsStudio(t *testing.T) {
	cases := []struct {
		suffix string
		hosts  []string
		want   string
	}{
		{"preview.app.buildy.tw", []string{"app.buildy.tw"}, "app.buildy.tw"},
		{"buildy-preview.tw", []string{"app.buildy.tw"}, ""},
		{"previews.example.net", []string{"studio.example.com"}, ""},
		{"p.example.co.uk", []string{"studio.example.co.uk"}, "studio.example.co.uk"},
		{"p.alice.github.io", []string{"bob.github.io"}, ""}, // a public suffix: different sites
		{"preview.example.com", nil, ""},
	}
	for _, c := range cases {
		if got := SameSiteAsStudio(c.suffix, c.hosts); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.suffix, c.hosts, got, c.want)
		}
	}
}
