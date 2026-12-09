package gitacct

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestEgressHosts(t *testing.T) {
	for _, c := range []struct {
		kind, base string
		want       string
	}{
		{GitVerse, "", "gitverse.ru api.gitverse.ru"},
		{GitHub, "", "github.com api.github.com"},
		{GitLab, "", "gitlab.com"},
		{GitLab, "https://gitlab.example.org", "gitlab.example.org"},
		{GitLab, "https://GitLab.Example.org:8443/gitlab", "gitlab.example.org:8443"},
	} {
		p, err := New(c.kind, c.base)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprint(p.EgressHosts())
		want := "[" + c.want + "]"
		if got != want {
			t.Errorf("%s %q: %s, want %s", c.kind, c.base, got, want)
		}
	}
}

func TestEgressBlocked(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	wrapped := fmt.Errorf("GitVerse is not reachable: %w", refused)
	if !EgressBlocked(wrapped) {
		t.Error("connection refused should be egress-blocked")
	}
	if !EgressBlocked(fmt.Errorf("git fetch: fatal: unable to access 'https://gitverse.ru/x.git/': Failed to connect to gitverse.ru port 443: Connection refused")) {
		t.Error("git's connection refused should be egress-blocked")
	}
	if !EgressBlocked(context.DeadlineExceeded) {
		t.Error("a timeout should be egress-blocked")
	}
	if EgressBlocked(ErrUnauthorized) {
		t.Error("401 is not egress")
	}
	if EgressBlocked(errors.New("GitVerse answered 404 to GET /user: no details")) {
		t.Error("an HTTP answer is not egress")
	}
	if EgressBlocked(nil) {
		t.Error("nil")
	}
}
