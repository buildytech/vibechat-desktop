package egressproxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/netpolicy"
)

func TestMain(m *testing.M) {
	if sock := os.Getenv("EGRESS_RELAY_SOCK"); sock != "" {
		os.Exit(RelayMain(sock, os.Getenv("EGRESS_RELAY_LISTEN")))
	}
	os.Exit(m.Run())
}

func TestProxyHTTPAllowDeny(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "allowed.test" && !strings.HasPrefix(r.Host, "allowed.test:") {
			t.Errorf("upstream host %q", r.Host)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "hello-allowed")
	}))
	defer upstream.Close()

	dir := t.TempDir()
	sock := filepath.Join(dir, "proxy.sock")
	p := netpolicy.Policy{Mode: netpolicy.Allowlist, Hosts: []string{"allowed.test"}}
	sv, err := ListenUnix(sock, p)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()
	sv.dialHTTP = func(req *http.Request) (*http.Response, error) {
		u, err := url.Parse(upstream.URL + req.URL.RequestURI())
		if err != nil {
			return nil, err
		}
		out, err := http.NewRequestWithContext(req.Context(), req.Method, u.String(), req.Body)
		if err != nil {
			return nil, err
		}
		out.Header = req.Header.Clone()
		out.Host = "allowed.test"
		return http.DefaultClient.Do(out)
	}

	c := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) {
				return &url.URL{Scheme: "http", Host: "proxy"}, nil
			},
			Dial: func(network, addr string) (net.Conn, error) { return net.Dial("unix", sock) },
		},
	}
	req, err := http.NewRequest(http.MethodGet, "http://allowed.test/hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(body) != "hello-allowed" {
		t.Fatalf("allowed: %d %s", res.StatusCode, body)
	}

	req, err = http.NewRequest(http.MethodGet, "http://denied.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("denied: want 403, got %d", res.StatusCode)
	}
}

func TestProxyConnectAllowDeny(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	p := netpolicy.Policy{Mode: netpolicy.Allowlist, Hosts: []string{"example.com", "www.example.com"}}
	sv, err := ListenTCP("127.0.0.1:0", p)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()
	proxy := "http://" + sv.Addr()

	out, err := exec.Command("curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", "20", "-I", "--proxy", proxy, "https://example.com/").CombinedOutput()
	if err != nil {
		t.Fatalf("allowed example.com: %v\n%s", err, out)
	}
	if code := strings.TrimSpace(string(out)); code != "200" && code != "301" && code != "302" {
		t.Fatalf("allowed example.com http_code %q", code)
	}

	out, _ = exec.Command("curl", "-sS", "-v", "--max-time", "20", "-I", "--proxy", proxy, "https://registry.npmjs.org/").CombinedOutput()
	if !strings.Contains(string(out), "403") {
		t.Fatalf("denied registry.npmjs.org: want 403 in output, got:\n%s", out)
	}
}

func TestJailProxyPattern(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := netpolicy.Policy{Mode: netpolicy.Allowlist, Hosts: []string{"example.com", "www.example.com"}}
	dir := t.TempDir()
	sock := filepath.Join(dir, "proxy.sock")
	sv, err := ListenUnix(sock, p)
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()

	script := fmt.Sprintf(`
set -e
export EGRESS_RELAY_SOCK=%s
export EGRESS_RELAY_LISTEN=127.0.0.1:19201
%s &
rp=$!
sleep 0.3
if curl -sS --max-time 5 -I https://example.com/ >/tmp/direct.out 2>/tmp/direct.err; then
  echo "DIRECT_OK"
  cat /tmp/direct.err
  exit 1
fi
echo "DIRECT_BLOCKED"
code=$(curl -sS -o /dev/null -w "%%{http_code}" --max-time 20 -I --proxy http://127.0.0.1:19201 https://example.com/ || true)
echo "ALLOWED_CODE=$code"
curl -sS -o /dev/null --max-time 20 -I --proxy http://127.0.0.1:19201 https://registry.npmjs.org/ >/tmp/denied.out 2>/tmp/denied.err || true
if grep -E "403|Forbidden" /tmp/denied.err >/dev/null 2>&1 || grep -E "403|Forbidden" /tmp/denied.out >/dev/null 2>&1; then
  echo "DENIED_403"
fi
kill $rp 2>/dev/null || true
case "$code" in
  200|301|302) exit 0 ;;
  *) echo "allowed host failed: $code"; exit 1 ;;
esac
`, sock, helper)

	args := []string{
		"--unshare-net",
		"--die-with-parent",
		"--proc", "/proc",
		"--dev", "/dev",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/bin", "/bin",
		"--ro-bind", "/lib", "/lib",
		"--tmpfs", "/tmp",
		"--ro-bind", helper, helper,
		"--ro-bind", sock, sock,
		"--chdir", "/",
	}
	for _, pth := range []string{"/lib64", "/etc/alternatives", "/etc/ssl", "/etc/ca-certificates", "/etc/pki", "/etc/resolv.conf"} {
		if _, err := os.Stat(pth); err == nil {
			args = append([]string{"--ro-bind", pth, pth}, args...)
		}
	}
	cmd := exec.Command("bwrap", append(args, "/bin/bash", "-lc", script)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jail: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "DIRECT_BLOCKED") {
		t.Fatalf("direct egress should be blocked:\n%s", got)
	}
	if !strings.Contains(got, "DENIED_403") {
		t.Fatalf("denied host should be 403:\n%s", got)
	}
}
