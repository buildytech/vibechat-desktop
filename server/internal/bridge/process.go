package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/server/internal/procgroup"
)

// StartOptions configure one bridge process.
type StartOptions struct {
	Install Install
	// Key is the Cursor API key. It is never put in the child's environment (the SDK hands its environment to every
	// agent shell, which would see it and record it in its environment snapshot): requests carry it in their body
	// (AgentOptions.apiKey, the catalog's options.apiKey). Here it only names the process and redacts its log.
	Key string
	// Home is the private agent home (HOME / USERPROFILE of the bridge): user-level .cursor/hooks.json and
	// sandbox.json live there, out of the agent's reach.
	Home string
	// StateRoot is the bridge's durable agent store.
	StateRoot string
	// Env is the base environment (os.Environ() unless a test sets it). CURSOR_API_KEY in it is dropped.
	Env []string
	// Extra is set on top of the filtered base (KEY=VALUE, later wins): the agent's offline toolchain (ADR 0011) and
	// CURSOR_RIPGREP_PATH, the one CURSOR_* name the host itself passes. Never a key or token.
	Extra []string
	// Log receives the bridge's stderr lines (already redacted of the key).
	Log func(string)
	// ReadyTimeout bounds the handshake (default 30 s).
	ReadyTimeout time.Duration
}

// Ready is the handshake line the bridge prints on stderr.
type Ready struct {
	SchemaVersion int    `json:"schemaVersion"`
	PID           int    `json:"pid"`
	URL           string `json:"url"`
	AuthTokenFile string `json:"authTokenFile"`
}

// Process is a running bridge.
type Process struct {
	*Client
	Ready   Ready
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
	once    sync.Once
}

const readyPrefix = "cursor-sdk-bridge ready "

// Start launches the bridge in its own process group and completes the handshake (ready line → token → Ping).
func Start(ctx context.Context, o StartOptions) (*Process, error) {
	if o.Key == "" {
		return nil, errors.New("no Cursor API key")
	}
	for _, d := range []string{o.Home, o.StateRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	cmd := procgroup.Command(o.Install.Executable(), "--host", "127.0.0.1", "--port", "0", "--state-root", o.StateRoot)
	cmd.Dir = o.Home
	cmd.Env = withExtra(childEnv(o.Env, o.Home), o.Extra)
	if dropped := droppedCursorVars(o.Env); len(dropped) > 0 && o.Log != nil {
		o.Log("bridge: not passing inherited " + strings.Join(dropped, ", ") + " (the app uses the default Cursor backend and its own key)")
	}
	procgroup.Prepare(cmd)
	readyCh := make(chan Ready, 1)
	tail := &tailLines{max: 40}
	sent := false
	var sentMu sync.Mutex
	onLine := func(line string) {
		sentMu.Lock()
		if !sent && strings.HasPrefix(line, readyPrefix) {
			var r Ready
			if json.Unmarshal([]byte(strings.TrimPrefix(line, readyPrefix)), &r) == nil {
				readyCh <- r
				sent = true
			}
		}
		sentMu.Unlock()
		red := Redact(line, o.Key)
		tail.add(red)
		if o.Log != nil {
			o.Log(red)
		}
	}
	// Writers, not pipes: cmd.Wait returns only after all output is consumed, so an early exit keeps its last lines.
	stdout, stderr := &lineWriter{onLine: onLine}, &lineWriter{onLine: onLine}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second // a grandchild holding the output open must not block Wait
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cursor-sdk-bridge could not start (%s): %w", o.Install.Executable(), err)
	}
	procgroup.Attach(cmd)
	p := &Process{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.waitErr = cmd.Wait()
		stdout.flush()
		stderr.flush()
		close(p.done)
	}()

	timeout := o.ReadyTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	var ready Ready
	select {
	case ready = <-readyCh:
	case <-p.done:
		err := exitedEarly(p, tail)
		if o.Log != nil { // the log file must keep it even when the UI shows only the first line
			o.Log("bridge: " + err.Error() + " [" + o.Install.Executable() + "]")
		}
		return nil, err
	case <-time.After(timeout):
		p.kill()
		return nil, errors.New("cursor-sdk-bridge did not become ready")
	case <-ctx.Done():
		p.kill()
		return nil, ctx.Err()
	}
	token, err := os.ReadFile(ready.AuthTokenFile)
	if err != nil {
		p.kill()
		return nil, fmt.Errorf("bridge token: %w", err)
	}
	p.Ready = ready
	p.Client = &Client{BaseURL: ready.URL, Token: strings.TrimSpace(string(token)), HTTP: &http.Client{}}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := p.Unary(pctx, "SdkBridgeControlService", "Ping", struct{}{}, nil); err != nil {
		p.kill()
		return nil, fmt.Errorf("bridge ping: %w", err)
	}
	return p, nil
}

// exitedEarly explains a bridge that died before its ready line: exit code and the last output lines (redacted).
func exitedEarly(p *Process, tail *tailLines) error {
	msg := fmt.Sprintf("cursor-sdk-bridge exited before it was ready (exit code %s)", DescribeExit(p.cmd.ProcessState))
	if t := tail.String(); t != "" {
		msg += ":\n" + t
	} else if p.waitErr != nil {
		msg += ": " + p.waitErr.Error()
	}
	return errors.New(msg)
}

// lineWriter turns a byte stream into lines.
type lineWriter struct {
	mu     sync.Mutex
	buf    []byte
	onLine func(string)
}

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, b...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(w.buf[:i]), "\r")
		w.buf = w.buf[i+1:]
		w.onLine(line)
	}
	if len(w.buf) > 1<<20 { // a runaway line without a newline
		w.onLine(string(w.buf))
		w.buf = nil
	}
	return len(b), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.onLine(strings.TrimRight(string(w.buf), "\r"))
		w.buf = nil
	}
}

// tailLines keeps the last max lines (each clipped to 500 bytes).
type tailLines struct {
	mu    sync.Mutex
	max   int
	lines []string
}

func (t *tailLines) add(l string) {
	if len(l) > 500 {
		l = l[:500] + "…"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, l)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
}

func (t *tailLines) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.Join(t.lines, "\n"))
}

// Alive reports whether the process still runs.
func (p *Process) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// Close shuts the bridge down: Shutdown RPC with a 5 s budget, then SIGTERM and a kill of the whole process group
// (a sandboxed shell can hold the bridge open), then removes the bridge's token folder.
func (p *Process) Close() {
	p.once.Do(func() {
		if p.Client != nil && p.Alive() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = p.Unary(ctx, "SdkBridgeControlService", "Shutdown", map[string]any{"graceSeconds": 2}, nil)
			cancel()
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
			}
		}
		procgroup.Stop(p.cmd, p.done, 3*time.Second)
		if f := p.Ready.AuthTokenFile; f != "" && strings.HasPrefix(filepath.Base(filepath.Dir(f)), "cursor-sdk-bridge-") {
			_ = os.RemoveAll(filepath.Dir(f))
		}
	})
}

func (p *Process) kill() { procgroup.Stop(p.cmd, p.done, time.Second) }

// SandboxBackendEnv selects the bubblewrap backend of the SDK's sandbox helper on Linux: unlike its default
// Landlock-only backend it gives every agent shell its own PID namespace and a fresh /proc, so the shell sees neither
// the server's nor the bridge's processes (their /proc entries, command lines, environment).
const SandboxBackendEnv = "CURSOR_SANDBOX_LINUX_BACKEND=bubblewrap"

// childEnv is base without any CURSOR_API_KEY / HOME / USERPROFILE / other CURSOR_* names, plus the private home and,
// on Linux, the sandbox backend. The Cursor key is not in it (see StartOptions.Key).
func childEnv(base []string, home string) []string {
	if base == nil {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		switch up {
		case "CURSOR_API_KEY", "HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CURSOR_SDK_BRIDGE_LOG":
			continue
		}
		// Any other inherited CURSOR_* (CURSOR_BACKEND_URL, CURSOR_DATA_DIR, …) would redirect the bridge to another
		// backend or state: the app always talks to the default Cursor backend. The SDK's own __CURSOR_* names (an
		// outer sandbox's __CURSOR_SANDBOX_ENV_RESTORE re-exports a whole environment, keys included, in every shell)
		// are dropped too.
		if cursorName(up) || providerKeyName(up) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
	if runtime.GOOS == "linux" {
		out = append(out, SandboxBackendEnv)
	}
	return out
}

// withExtra sets each KEY=VALUE of extra on env (replacing an earlier value of the name); the key, HOME and the
// backend stay the host's own: CURSOR_API_KEY, HOME, USERPROFILE, XDG_CONFIG_HOME and CURSOR_* other than
// CURSOR_RIPGREP_PATH are ignored in extra.
func withExtra(env, extra []string) []string {
	for _, kv := range extra {
		name, _, ok := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		if !ok || name == "" {
			continue
		}
		switch {
		case up == "CURSOR_RIPGREP_PATH":
		case up == "HOME", up == "USERPROFILE", up == "XDG_CONFIG_HOME", cursorName(up):
			continue
		}
		kept := env[:0:0]
		for _, e := range env {
			if n, _, _ := strings.Cut(e, "="); n != name {
				kept = append(kept, e)
			}
		}
		env = append(kept, kv)
	}
	return env
}

// droppedCursorVars names the inherited CURSOR_* variables childEnv leaves out (names only, never values).
func droppedCursorVars(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	var out []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if cursorName(strings.ToUpper(name)) {
			out = append(out, name)
		}
	}
	return out
}

// cursorName reports an upper-cased environment name the bridge must not inherit: CURSOR_* and the SDK's __CURSOR_*.
// providerKeyName: a Pi provider key (VIBECHAT_<NAME>_KEY). The server keeps them out of its environment
// (internal/credentials); this is the second line, for a server started by hand with keys exported.
func providerKeyName(up string) bool {
	return strings.HasPrefix(up, "VIBECHAT_") && strings.HasSuffix(up, "_KEY")
}

func cursorName(up string) bool {
	return strings.HasPrefix(strings.TrimLeft(up, "_"), "CURSOR_")
}

// Redact removes key from s.
func Redact(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[redacted]")
}

// CleanStale removes token folders of bridges that died without cleaning up (left in the temp dir).
func CleanStale(tmp string, olderThan time.Duration) {
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "cursor-sdk-bridge-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > olderThan {
			_ = os.RemoveAll(filepath.Join(tmp, e.Name()))
		}
	}
}
