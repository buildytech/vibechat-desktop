package remote

import (
	"strings"
	"testing"
)

func TestCheckEgressHosts(t *testing.T) {
	got, err := checkEgressHosts([]string{"GitVerse.ru", " api.gitverse.ru ", "gitverse.ru", ""})
	if err != nil || strings.Join(got, " ") != "gitverse.ru api.gitverse.ru" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range [][]string{{"a.com; rm -rf /"}, {"$(x).com"}, {"../etc"}, {"localhost"}, {"1.2.3.4"}, {}} {
		if _, err := checkEgressHosts(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if m := ManualEgressCommands([]string{"gitverse.ru", "api.gitverse.ru"}); m != "echo gitverse.ru >> /etc/vibechat/egress.domains\necho api.gitverse.ru >> /etc/vibechat/egress.domains\n/usr/local/sbin/vibechat-egress\n" {
		t.Errorf("manual %q", m)
	}
}
