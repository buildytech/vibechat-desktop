package host

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/gitacct"
)

// TestAddGitAccountEgressBlocked: when the provider's API refuses the connection (the egress ACL), the 400 carries
// code egress_blocked and the provider's hosts, so the Studio offers "Allow <hosts> in egress" (ADR 0026).
func TestAddGitAccountEgressBlocked(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String()
	_ = ln.Close() // nothing listens here: connection refused
	old := newGitProvider
	newGitProvider = func(kind, base string) (*gitacct.Provider, error) {
		p, err := gitacct.New(kind, base)
		if err != nil {
			return nil, err
		}
		return p.WithEndpoints(dead, dead+"/"), nil
	}
	t.Cleanup(func() { newGitProvider = old })
	h, _, _ := gitHost(t)
	code, raw := rawCall(t, h, "POST", "/git/accounts", `{"provider":"gitverse","token":"gv_FAKEtoken_1234567890"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("%d %s", code, raw)
	}
	var out struct {
		Error  string `json:"error"`
		Code   string `json:"code"`
		Egress *struct {
			Hosts  []string `json:"hosts"`
			Reason string   `json:"reason"`
		} `json:"egress"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Code != "egress_blocked" || out.Egress == nil || strings.Join(out.Egress.Hosts, " ") != "gitverse.ru api.gitverse.ru" || out.Egress.Reason != "git:gitverse" {
		t.Fatalf("no egress offer: %s", raw)
	}
	if strings.Contains(raw, "gv_FAKEtoken") {
		t.Fatal("token in the answer")
	}
}
