package host

import "testing"

func TestProjectSlug(t *testing.T) {
	for in, want := range map[string]string{
		"\u041a\u043e\u0444\u0435\u0439\u043d\u044f \u0417\u0435\u0440\u043d\u043e": "kofeynya-zerno",
		"Northwind Bikes": "northwind-bikes",
		"\u0421\u0442\u0443\u0434\u0438\u044f \u0439\u043e\u0433\u0438 «\u041f\u0440\u0430\u043d\u0430»": "studiya-yogi-prana",
		"!!!": "project",
		"日本":  "project",
	} {
		if got := projectSlug(in); got != want {
			t.Errorf("projectSlug(%q) = %q, want %q", in, got, want)
		}
	}
}
