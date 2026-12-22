package provision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeHost models the host's state per step: a check passes once its apply ran. Every script must parse (bash -n).
type fakeHost struct {
	t        *testing.T
	done     map[string]bool
	refuse   string
	noEffect string // a step whose apply leaves the check failing
	token    string // the server's current token
	n        int
	timer    bool // the rollback timer is armed
	dropIn   bool
	calls    []string
	scripts  []string
	names    string // stdout of egress:names
	stdins   map[string][]byte
}

var markerRe = regexp.MustCompile(`^# vibechat-step:([a-z]+):([a-z]+)\n`)

func newFake(t *testing.T) *fakeHost { return &fakeHost{t: t, done: map[string]bool{}} }

func (f *fakeHost) Run(_ context.Context, script string, stdin []byte) (Result, error) {
	m := markerRe.FindStringSubmatch(script)
	if m == nil {
		f.t.Fatalf("script without marker:\n%s", script)
	}
	// The script on stdin, as the SSH runner sends it: a command-line argument is re-parsed on Windows (Git Bash).
	parse := exec.Command("bash", "-n")
	parse.Stdin = strings.NewReader(script)
	if out, err := parse.CombinedOutput(); err != nil {
		f.t.Fatalf("%s:%s does not parse: %v\n%s\n%s", m[1], m[2], err, out, script)
	}
	id, phase := m[1], m[2]
	f.calls = append(f.calls, id+":"+phase)
	f.scripts = append(f.scripts, script)
	code := func(ok bool) Result {
		if ok {
			return Result{}
		}
		return Result{Code: todoExit}
	}
	switch id + ":" + phase {
	case "preflight:check":
		if f.refuse != "" {
			return Result{Stderr: []byte("refuse: " + f.refuse + "\n"), Code: refuseExit}, nil
		}
		return Result{}, nil
	case "token:check":
		return code(f.token != "" && string(stdin) == "Authorization: Bearer "+f.token+"\n"), nil
	case "token:apply":
		f.n++
		f.token = fmt.Sprintf("tok%dsecretvalue", f.n)
		return Result{Stdout: []byte(f.token + "\n")}, nil
	case "egress:names":
		return Result{Stdout: []byte(f.names)}, nil
	case "edition:apply":
		if f.stdins == nil {
			f.stdins = map[string][]byte{}
		}
		f.stdins[id] = stdin
		f.done[id] = true
		return Result{Stdout: []byte("edition t (private-server): wrote /var/lib/vibechat/contour.json\n")}, nil
	case "verify:doctor", "verify:snapshot", "state:write":
		return Result{}, nil
	case "lockdown:check":
		return code(f.dropIn && !f.timer), nil
	case "lockdown:arm":
		f.timer = true
		return Result{}, nil
	case "lockdown:apply":
		f.dropIn = true
		return Result{}, nil
	case "lockdown:cancel":
		f.timer = false
		return Result{}, nil
	}
	switch phase {
	case "check":
		return code(f.done[id]), nil
	case "apply":
		if id != f.noEffect {
			f.done[id] = true
		}
		return Result{}, nil
	}
	f.t.Fatalf("unexpected %s:%s", id, phase)
	return Result{}, nil
}

func (f *fakeHost) applied() []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasSuffix(c, ":apply") {
			out = append(out, strings.TrimSuffix(c, ":apply"))
		}
	}
	return out
}

type app struct {
	token     string
	confirm   error
	order     []string
	states    map[string]string
	details   []string
	logs      []string
	verifyErr error
}

func (a *app) hooks(r Runner) Hooks {
	a.states = map[string]string{}
	return Hooks{
		Connect:  func(context.Context) (Runner, error) { return r, nil },
		TokenGet: func() string { return a.token },
		TokenSet: func(tok string) error { a.token = tok; return nil },
		Verify:   func(context.Context) error { a.order = append(a.order, "verify"); return a.verifyErr },
		Confirm:  func(context.Context) error { a.order = append(a.order, "confirm"); return a.confirm },
		Progress: func(step, state, detail string) {
			a.states[step] = state
			a.details = append(a.details, detail)
		},
		Log: func(s string) { a.logs = append(a.logs, s) },
	}
}

func cfg() Config {
	return Config{
		AppKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq3mVt5Hq2wq7o0nQe1bW8E2k9h2f3dC4mUe6rJk1aB vibechat-desktop",
		DebURL: "https://example.test/v0.1.7/factory-server-linux-amd64.deb", SumsURL: "https://example.test/v0.1.7/SHA256SUMS",
	}
}

func TestRunTwiceIsIdempotent(t *testing.T) {
	f := newFake(t)
	a := &app{}
	if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	want := []string{StepIncus, StepContainer, StepServer, StepEgress, StepToken, StepTunnel, StepLockdown}
	if got := f.applied(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("first run applied %v, want %v", got, want)
	}
	for _, s := range Steps {
		if want := map[bool]string{true: Skipped, false: Done}[s == StepEdition || s == StepDomain]; a.states[s] != want {
			t.Errorf("first run: %s %s", s, a.states[s])
		}
	}
	first := a.token
	f.calls = nil
	if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := f.applied(); len(got) != 0 {
		t.Fatalf("second run applied %v", got)
	}
	for _, s := range Steps {
		want := Skipped
		if s == StepConnect || s == StepPreflight || s == StepVerify {
			want = Done // check-only steps run every time
		}
		if a.states[s] != want {
			t.Errorf("second run: %s %s, want %s", s, a.states[s], want)
		}
	}
	if a.token != first {
		t.Error("the second run made a new token")
	}
}

func TestEachStepContinuesWhereItStopped(t *testing.T) {
	for i, stop := range []string{StepIncus, StepContainer, StepServer, StepEgress, StepTunnel} {
		f := newFake(t)
		f.noEffect = stop
		a := &app{}
		err := Run(context.Background(), cfg(), a.hooks(f))
		var pe *Error
		if !errors.As(err, &pe) || pe.Step != stop || pe.Code != ProblemStepFailed || a.states[stop] != Failed {
			t.Fatalf("%d %s: %v %+v", i, stop, err, a.states)
		}
		f.noEffect, f.calls = "", nil
		if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
			t.Fatalf("rerun after %s: %v", stop, err)
		}
		if got := f.applied(); len(got) == 0 || got[0] != stop {
			t.Errorf("rerun after %s applied %v", stop, got)
		}
	}
}

func TestPreflightRefusesOtherSystems(t *testing.T) {
	f := newFake(t)
	f.refuse = "Debian 13 is required, this server runs Ubuntu 24.04.1 LTS"
	a := &app{}
	err := Run(context.Background(), cfg(), a.hooks(f))
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != ProblemUnsupported || pe.Step != StepPreflight || !strings.Contains(pe.Message, "Ubuntu") {
		t.Fatalf("%v", err)
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "preflight:") {
			t.Errorf("ran %s after a refusal", c)
		}
	}
	if a.states[StepIncus] != "" {
		t.Error("incus started")
	}
}

func TestTokenGoesToTheKeychainOnly(t *testing.T) {
	f := newFake(t)
	a := &app{}
	if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if a.token == "" || a.token != f.token {
		t.Fatalf("keychain %q, server %q", a.token, f.token)
	}
	all := strings.Join(f.scripts, "\n") + strings.Join(a.details, "\n") + strings.Join(a.logs, "\n")
	if strings.Contains(all, a.token) {
		t.Fatal("the token is in a script, a progress detail or the log")
	}
	// A token the server no longer accepts (reinstalled server): a new one.
	f.token = "changed"
	f.calls = nil
	if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := f.applied(); strings.Join(got, ",") != StepToken {
		t.Errorf("applied %v", got)
	}
}

func TestLockdownWaitsForTheAppsConfirmation(t *testing.T) {
	f := newFake(t)
	a := &app{confirm: errors.New("key login refused")}
	err := Run(context.Background(), cfg(), a.hooks(f))
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != ProblemNotConfirmed || pe.Step != StepLockdown {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(pe.Message, "5m0s") {
		t.Errorf("message %q", pe.Message)
	}
	if !f.timer {
		t.Fatal("the rollback timer was cancelled without a confirmation")
	}
	var lock []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "lockdown:") {
			lock = append(lock, c)
		}
	}
	if strings.Join(lock, ",") != "lockdown:check,lockdown:arm,lockdown:apply" {
		t.Errorf("lockdown calls %v", lock)
	}
	// The timer fired (password login back); the next run confirms and cancels it.
	f.timer, f.dropIn, f.calls = false, false, nil
	a.confirm, a.order = nil, nil
	if err := Run(context.Background(), cfg(), a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	lock = nil
	for _, c := range f.calls {
		if strings.HasPrefix(c, "lockdown:") {
			lock = append(lock, c)
		}
	}
	if strings.Join(lock, ",") != "lockdown:check,lockdown:arm,lockdown:apply,lockdown:cancel,lockdown:check" || f.timer {
		t.Errorf("lockdown calls %v, timer %v", lock, f.timer)
	}
	if strings.Join(a.order, ",") != "verify,confirm" {
		t.Errorf("order %v", a.order)
	}
}

func TestVerifyFailureStopsBeforeLockdown(t *testing.T) {
	f := newFake(t)
	a := &app{verifyErr: errors.New("no hello")}
	err := Run(context.Background(), cfg(), a.hooks(f))
	var pe *Error
	if !errors.As(err, &pe) || pe.Step != StepVerify {
		t.Fatalf("%v", err)
	}
	if f.dropIn || f.timer {
		t.Fatal("lockdown ran after a failed verify")
	}
}

func scriptsOf(t *testing.T) map[string]string {
	f := newFake(t)
	c := cfg()
	c.RootKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB1rootkeyrootkeyrootkeyrootkeyroo me@laptop"
	c.AdminKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB1adminkeyadminkeyadminkeyadminkey vibechat-admin"
	if err := Run(context.Background(), c, (&app{}).hooks(f)); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for i, c := range f.calls {
		out[c] += f.scripts[i]
	}
	return out
}

func TestScriptsSayWhatTheArchitectureSays(t *testing.T) {
	s := scriptsOf(t)
	has := func(key string, subs ...string) {
		t.Helper()
		for _, sub := range subs {
			if !strings.Contains(s[key], sub) {
				t.Errorf("%s lacks %q", key, sub)
			}
		}
	}
	has("preflight:check", `"${ID:-}" = debian`, `"${VERSION_ID:-}" = 13`, "amd64")
	has("incus:apply", "apt-get install -y -qq incus", "incus admin init --minimal")
	has("container:apply", `limits.cpu="$cpu" limits.memory="$mem" security.nesting=true`, "swapon", "SWAPSIZE='2G'",
		`snapshots.schedule="$SNAP_SCHEDULE" snapshots.expiry="$SNAP_EXPIRY"`, "SNAP_SCHEDULE='@daily'", "SNAP_EXPIRY='7d'", "size=15GiB", "btrfs size=18GiB",
		"listen=tcp:127.0.0.1:18120 connect=tcp:127.0.0.1:18120 bind=host", "listen=tcp:127.0.0.1:18121 connect=tcp:127.0.0.1:18121 bind=host",
		"images:debian/13", "ipv6.address=none", "security.privileged")
	has("server:apply", "sha256sum -c --strict --quiet want", BunSHA256, "apt-get install -y -qq --reinstall /root/factory-server.deb",
		"ln -sfn bun /var/lib/vibechat/.bun/bin/node", "apt-get install -y -qq unattended-upgrades", "https://deb.debian.org",
		"gcc libc6-dev make ripgrep")
	has("server:check", "command -v $c", "curl bwrap make")
	has("preflight:check", "nproc", "need=20480")
	has("egress:apply", "security.acls.default.egress.action=reject", `destination_port: "443"`, "registry.npmjs.org", "api.cursor.com", "api2.cursor.sh", "bun.sh",
		"OnUnitActiveSec=10min", "--mode 0644")
	has("token:apply", "factory-server token new --label desktop 2>/dev/null")
	has("tunnel:apply", `LINE='restrict,port-forwarding,permitopen="127.0.0.1:18120",permitopen="127.0.0.1:18121" ssh-ed25519 `, "--shell /usr/sbin/nologin")
	has("lockdown:arm", "systemd-run", `SECS='300'`, `--on-active="${SECS}s"`, "nft delete table inet")
	has("lockdown:apply", "nft -c -f", "jump wan", "tcp dport { $ports } accept", "LLMNR=no", "systemctl enable -q \"$FW_UNIT.service\"")
	has("lockdown:check", "nft list table inet", "cmp -s")
	has("lockdown:apply", "PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin prohibit-password\n", "/usr/sbin/sshd -t", "me@laptop", "vibechat-admin", `for key in "$ADMIN_KEY" "$ROOT_KEY"`)
	has("lockdown:check", `grep -qxF "$ADMIN_KEY" /root/.ssh/authorized_keys`)
	if strings.Contains(s["container:apply"], "security.privileged=true") {
		t.Error("a privileged container")
	}
	for k, v := range s {
		if strings.Contains(v, "core.https_address") || strings.Contains(v, "incus config trust") {
			t.Errorf("%s opens the Incus API", k)
		}
	}
}

func TestConfigIsChecked(t *testing.T) {
	bad := []func(*Config){
		func(c *Config) { c.Container = "Bad Name" },
		func(c *Config) { c.AppKey = "" },
		func(c *Config) { c.RootKey = "ssh-ed25519 AAAA\nPermitRootLogin yes" },
		func(c *Config) { c.AdminKey = "ssh-ed25519 AAAA\nPermitRootLogin yes" },
		func(c *Config) { c.DebURL = "file:///etc/passwd" },
		func(c *Config) { c.SumsURL = "https://x/'; reboot; '" },
		func(c *Config) { c.Domains = []string{"evil.com; rm -rf /"} },
	}
	for i, mod := range bad {
		c := cfg()
		mod(&c)
		f := newFake(t)
		err := Run(context.Background(), c, (&app{}).hooks(f))
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != ProblemBadInput || len(f.calls) != 0 {
			t.Errorf("%d: %v, calls %v", i, err, f.calls)
		}
	}
}

func TestQuote(t *testing.T) {
	for _, s := range []string{"", "a b", `it's`, `"$(reboot)"`, "x\ny"} {
		out, err := exec.Command("bash", "-c", "printf %s "+quote(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q → %q %v", s, out, err)
		}
	}
}

func TestReleaseURLs(t *testing.T) {
	deb, sums := ReleaseURLs("v0.1.7")
	if deb != "https://github.com/buildytech/factory/releases/download/v0.1.7/factory-server-linux-amd64.deb" || !strings.HasSuffix(sums, "/v0.1.7/SHA256SUMS") {
		t.Fatal(deb, sums)
	}
	if !urlRe.MatchString(deb) {
		t.Fatal("release URL refused by the config check")
	}
}

func TestDefaults(t *testing.T) {
	c := cfg()
	if err := c.defaults(); err != nil {
		t.Fatal(err)
	}
	if c.Container != "vibechat-owner" || c.RollbackAfter != 5*time.Minute || len(c.Domains) != len(DefaultDomains) {
		t.Fatalf("%+v", c)
	}
	var b bytes.Buffer
	for _, d := range DefaultDomains {
		b.WriteString(d)
	}
	for _, want := range []string{"cursor.sh", "registry.npmjs.org", "bun.sh", "github.com"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("allowlist lacks %s", want)
		}
	}
}

// limitsSh: at most 2 CPUs and 4 GiB, 75% of the memory on a smaller host.
func TestLimitsFollowTheHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script runs on the Debian host (nproc, /proc/meminfo)")
	}
	out, err := exec.Command("bash", "-c", "set -eu\n"+limitsSh+`echo "$cpu $mem"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || (f[0] != "1" && f[0] != "2") || !regexp.MustCompile(`^([0-9]+MiB|4GiB)$`).MatchString(f[1]) {
		t.Fatalf("limits %q", out)
	}
}

// The inbound filter allows sshd's ports on the default-route interfaces and drops the rest there.
func TestFirewallRules(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script runs on the Debian host (GNU tools)")
	}
	dir := t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("ip", `case "$1" in -4) echo "default via 192.0.2.1 dev eth0 proto dhcp";; -6) echo "default via fe80::1 dev ens3 proto ra";; esac`+"\n")
	stub("sshd", "printf 'port 22\\nport 2222\\npasswordauthentication no\\n'\n")
	body := strings.ReplaceAll(firewallRules, "/usr/sbin/sshd", filepath.Join(dir, "sshd"))
	sc := "set -euo pipefail\nFW_FILE=" + quote(filepath.Join(dir, "fw.nft")) + "\nFW_TABLE=vibechat_host\n" + body
	cmd := exec.Command("bash", "-c", sc)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "fw.nft.new"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`iifname { "ens3","eth0" } jump wan`, "tcp dport { 22,2222 } accept", "policy accept;", "ct state established,related accept", "\t\tdrop\n", "delete table inet vibechat_host"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("rules lack %q:\n%s", want, raw)
		}
	}
}

const testEdition = `{"schemaVersion":1,"edition":"ru-garage","profile":"private-server","contour":"ru","dataRegion":"ru","runtimes":["pi"],
"providers":[{"id":"gigachat","keyEnv":"VIBECHAT_GIGACHAT_AUTH_KEY","gigachat":{"scope":"GIGACHAT_API_PERS"}},{"id":"cloudru","keyEnv":"VIBECHAT_CLOUDRU_KEY"}],"templates":["svelte"]}`

// The Edition step: the keys reach the host on stdin only (never in a script), the egress step adds the contour's
// provider hosts (host:port kept), and a second run with the same edition does nothing.
func TestEditionStepKeysOnStdinAndHosts(t *testing.T) {
	f := newFake(t)
	f.names = "api2.cursor.sh\n# edition\napi.giga.chat\nngw.devices.sberbank.ru:9443\nfoundation-models.api.cloud.ru\n"
	a := &app{}
	c := cfg()
	c.Edition = []byte(testEdition)
	secret := "c2VjcmV0LWdpZ2FjaGF0LWtleQ=="
	c.Keys = map[string]string{"VIBECHAT_GIGACHAT_AUTH_KEY": secret, "VIBECHAT_CLOUDRU_KEY": "cloudru-secret"}
	if err := Run(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if a.states[StepEdition] != Done {
		t.Fatalf("edition %s", a.states[StepEdition])
	}
	if got := string(f.stdins[StepEdition]); got != "VIBECHAT_CLOUDRU_KEY=cloudru-secret\nVIBECHAT_GIGACHAT_AUTH_KEY="+secret+"\n" {
		t.Fatalf("stdin %q", got)
	}
	var egress string
	for i, sc := range f.scripts {
		if strings.Contains(sc, secret) || strings.Contains(sc, "cloudru-secret") {
			t.Fatalf("a key is in the script of %s", f.calls[i])
		}
		if f.calls[i] == "egress:apply" {
			egress = sc
		}
	}
	for _, want := range []string{"\napi.giga.chat\n", "\nngw.devices.sberbank.ru:9443\n", "\nfoundation-models.api.cloud.ru\n"} {
		if !strings.Contains(egress, want) {
			t.Errorf("egress.domains lacks %q", want)
		}
	}
	if strings.Count(egress, "api2.cursor.sh") != 1 {
		t.Error("a default name is listed twice")
	}
	for _, l := range a.logs {
		if strings.Contains(l, secret) {
			t.Fatal("a key in the log")
		}
	}
	f.calls = nil
	if err := Run(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := f.applied(); len(got) != 0 {
		t.Fatalf("second run applied %v", got)
	}
}

func TestEditionInputIsChecked(t *testing.T) {
	bad := map[string]Config{}
	c := cfg()
	c.Edition = []byte(testEdition)
	c.Keys = map[string]string{"VIBECHAT_OTHER_KEY": "x"}
	bad["foreign key name"] = c
	c = cfg()
	c.Edition = []byte(strings.Replace(testEdition, "private-server", "saas-ru", 1))
	bad["saas"] = c
	c = cfg()
	c.Edition = []byte(testEdition)
	c.Keys = map[string]string{"VIBECHAT_CLOUDRU_KEY": "a\nVIBECHAT_X_KEY=b"}
	bad["two lines"] = c
	c = cfg()
	c.Keys = map[string]string{"VIBECHAT_CLOUDRU_KEY": "a"}
	bad["keys without edition"] = c
	for name, c := range bad {
		f := newFake(t)
		a := &app{}
		var pe *Error
		if err := Run(context.Background(), c, a.hooks(f)); !errors.As(err, &pe) || pe.Code != ProblemBadInput {
			t.Errorf("%s: %v", name, err)
		}
	}
	info, err := ParseEdition([]byte(strings.Replace(testEdition, `"runtimes":["pi"]`, `"runtimes":["pi","cursor-sdk"]`, 1)))
	if err != nil || strings.Join(info.KeyNames, ",") != "VIBECHAT_GIGACHAT_AUTH_KEY,VIBECHAT_CLOUDRU_KEY,CURSOR_API_KEY" {
		t.Fatal(info, err)
	}
}

// ApplyEdition on a server set up before: only the edition (forced), egress and verify steps; no package, token,
// tunnel or lockdown step runs.
func TestApplyEditionTouchesOnlyItsSteps(t *testing.T) {
	f := newFake(t)
	f.done[StepEdition] = true // the same edition is there: Apply edition still applies (new keys)
	a := &app{}
	c := Config{Edition: []byte(testEdition), Keys: map[string]string{"VIBECHAT_CLOUDRU_KEY": "k"}}
	if err := ApplyEdition(context.Background(), c, a.hooks(f)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.applied(), ","); got != "edition,egress" {
		t.Fatalf("applied %s", got)
	}
	for _, call := range f.calls {
		for _, no := range []string{"server:", "token:", "tunnel:", "lockdown:", "incus:", "container:", "preflight:"} {
			if strings.HasPrefix(call, no) {
				t.Fatalf("ApplyEdition ran %s", call)
			}
		}
	}
	// The wizard's state.json stays: an edition run records itself in edition-state.json.
	records := 0
	for i, call := range f.calls {
		if strings.HasPrefix(call, "state:write") {
			records++
			if !strings.Contains(f.scripts[i], "F='edition-state.json'") {
				t.Fatalf("ApplyEdition replaced the wizard's state.json:\n%s", f.scripts[i])
			}
		}
	}
	if records == 0 {
		t.Fatal("ApplyEdition recorded nothing")
	}
	if err := ApplyEdition(context.Background(), Config{}, a.hooks(f)); err == nil {
		t.Fatal("no edition accepted")
	}
}

// The edition check compares the file the server writes (edition apply: trimmed, one newline), so an edition.json
// without a final newline, or with extra space, is still the same edition after it is applied.
func TestEditionCheckWantsTheWrittenFile(t *testing.T) {
	body := strings.TrimSpace(testEdition)
	for _, in := range []string{body, body + "\n", "\n" + body + "\n\n"} {
		w := &wizard{cfg: Config{Edition: []byte(in)}}
		if got := w.editionVars()["WANT"]; got != sha(body+"\n") {
			t.Fatalf("%q: WANT %s", in, got)
		}
	}
}

// A key left empty is skipped: the edition check wants only the keys that were given in this run.
func TestEditionCheckWantsOnlyGivenKeys(t *testing.T) {
	info, err := ParseEdition([]byte(testEdition))
	if err != nil || len(info.KeyNames) == 0 {
		t.Fatalf("%v %v", info, err)
	}
	w := &wizard{cfg: Config{Edition: []byte(testEdition), Keys: map[string]string{}}}
	if got := w.editionVars()["NAMES"]; got != "" {
		t.Fatalf("no keys given: NAMES %q", got)
	}
	w.cfg.Keys[info.KeyNames[0]] = " value "
	if got := w.editionVars()["NAMES"]; got != info.KeyNames[0] {
		t.Fatalf("one key given: NAMES %q", got)
	}
	w.cfg.Keys[info.KeyNames[0]] = "  "
	if got := w.editionVars()["NAMES"]; got != "" {
		t.Fatalf("blank key: NAMES %q", got)
	}
}
