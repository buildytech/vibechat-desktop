package provision

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// UpgradeSteps is the fixed order of steps for upgrading an existing server to factory-server over SSH.
var UpgradeSteps = []string{
	StepConnect,
	StepServer,
	StepToken,
	StepVerify,
}

// UpgradeConfig configures an in-place server upgrade over SSH.
type UpgradeConfig struct {
	Container string // Incus instance name if present, default "vibechat-owner"
	DebURL    string // factory-server .deb URL (default LatestReleaseURLs)
	SumsURL   string // SHA256SUMS URL (default LatestReleaseURLs)
}

// UpgradeHooks connect Upgrade to SSH, the keychain, and the app's UI progress.
type UpgradeHooks struct {
	Connect  func(ctx context.Context) (Runner, error)
	TokenGet func() string
	TokenSet func(token string) error
	Verify   func(ctx context.Context) error
	Progress func(step, state, detail string)
	Log      func(string)
}

func (c *UpgradeConfig) defaults() error {
	if c.Container == "" {
		c.Container = "vibechat-owner"
	}
	if c.DebURL == "" || c.SumsURL == "" {
		c.DebURL, c.SumsURL = LatestReleaseURLs()
	}
	if !nameRe.MatchString(c.Container) {
		return fmt.Errorf("%q is not an instance name", c.Container)
	}
	if !urlRe.MatchString(c.DebURL) || !urlRe.MatchString(c.SumsURL) {
		return errors.New("the server package URLs are not http(s) URLs")
	}
	return nil
}

// ParseTokenOutput extracts the raw host token from factory-server token new output
// (either "id=... label=... scopes=...\ntoken=<raw>" or a single-line token).
func ParseTokenOutput(out string) (string, error) {
	var tok string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "token="); ok {
			tok = strings.TrimSpace(after)
			break
		}
	}
	if tok == "" {
		tok = strings.TrimSpace(out)
	}
	if tok == "" || len(tok) > 256 || strings.ContainsAny(tok, " \n\r\t") {
		return "", errors.New("factory-server token new did not print one token")
	}
	return tok, nil
}

// Upgrade migrates or upgrades an existing server (Incus container or direct host) to factory-server.
// Legacy vibechat-server.service is stopped and disabled if present before factory-server.service is started.
func Upgrade(ctx context.Context, cfg UpgradeConfig, h UpgradeHooks) error {
	if h.Progress == nil {
		h.Progress = func(string, string, string) {}
	}
	if h.Log == nil {
		h.Log = func(string) {}
	}
	if err := cfg.defaults(); err != nil {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: err.Error()}
	}
	if h.Connect == nil || h.TokenGet == nil || h.TokenSet == nil || h.Verify == nil {
		return &Error{Step: StepConnect, Code: ProblemBadInput, Message: "upgrade hooks are incomplete"}
	}

	h.Progress(StepConnect, Running, "")
	runner, err := h.Connect(ctx)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			pe.Step = StepConnect
			h.Progress(StepConnect, Failed, pe.Message)
			return pe
		}
		h.Progress(StepConnect, Failed, err.Error())
		return &Error{Step: StepConnect, Code: ProblemUnreachable, Message: err.Error()}
	}
	h.Progress(StepConnect, Done, "")

	w := &wizard{
		cfg: Config{
			Container: cfg.Container,
			DebURL:    cfg.DebURL,
			SumsURL:   cfg.SumsURL,
		},
		h: Hooks{
			TokenGet: h.TokenGet,
			TokenSet: h.TokenSet,
			Verify:   h.Verify,
			Progress: h.Progress,
			Log:      h.Log,
		},
		r: runner,
	}

	h.Progress(StepServer, Running, "")
	if repo, tag, ok := releaseTagOf(cfg.SumsURL); ok {
		api := w.releaseAPI
		if api == "" {
			api = releaseAPI
		}
		if checkReleasePublished(ctx, api, repo, tag, "factory-server-linux-amd64.deb", "SHA256SUMS") == releaseMissing {
			msg := notPublishedMessage(tag)
			h.Progress(StepServer, Failed, msg)
			return &Error{Step: StepServer, Code: ProblemStepFailed, Message: msg}
		}
	}
	vars := w.vars(map[string]string{
		"DEB_URL":  cfg.DebURL,
		"SUMS_URL": cfg.SumsURL,
	})
	if _, err := w.sh(ctx, script(StepServer, "upgrade", vars, upgradeServerApply), nil); err != nil {
		h.Progress(StepServer, Failed, err.Error())
		return &Error{Step: StepServer, Code: ProblemStepFailed, Message: err.Error()}
	}
	h.Progress(StepServer, Done, "")

	h.Progress(StepToken, Running, "")
	tok := strings.TrimSpace(h.TokenGet())
	tokenOK := false
	if tok != "" {
		ok, err := w.checkScript(ctx, script(StepToken, "upgrade-check", w.vars(nil), upgradeTokenCheck), []byte("Authorization: Bearer "+tok+"\n"))
		if err == nil && ok {
			tokenOK = true
		}
	}
	if tokenOK {
		h.Progress(StepToken, Skipped, "")
	} else {
		res, err := w.r.Run(ctx, script(StepToken, "upgrade-apply", w.vars(nil), upgradeTokenApply), nil)
		if err != nil {
			h.Progress(StepToken, Failed, err.Error())
			return &Error{Step: StepToken, Code: ProblemStepFailed, Message: err.Error()}
		}
		if res.Code != 0 {
			msg := fmt.Sprintf("exit %d: %s", res.Code, tail(res.Stderr))
			h.Progress(StepToken, Failed, msg)
			return &Error{Step: StepToken, Code: ProblemStepFailed, Message: msg}
		}
		newTok, err := ParseTokenOutput(string(res.Stdout))
		if err != nil {
			h.Progress(StepToken, Failed, err.Error())
			return &Error{Step: StepToken, Code: ProblemStepFailed, Message: err.Error()}
		}
		if err := h.TokenSet(newTok); err != nil {
			msg := fmt.Sprintf("the host token was not saved in the system keychain: %v", err)
			h.Progress(StepToken, Failed, msg)
			return &Error{Step: StepToken, Code: ProblemStepFailed, Message: msg}
		}
		h.Progress(StepToken, Done, "")
	}

	h.Progress(StepVerify, Running, "")
	if err := h.Verify(ctx); err != nil {
		h.Progress(StepVerify, Failed, err.Error())
		return &Error{Step: StepVerify, Code: ProblemStepFailed, Message: err.Error()}
	}
	h.Progress(StepVerify, Done, "")
	return nil
}

const upgradeHelpers = `
SUDO=""
if [ "$(id -u)" -ne 0 ]; then
  if command -v sudo >/dev/null 2>&1 && sudo -n true >/dev/null 2>&1; then
    SUDO="sudo -n"
  else
    echo "root or passwordless sudo is required to upgrade the server" >&2
    exit 1
  fi
fi
USE_INCUS=0
if command -v incus >/dev/null 2>&1 && $SUDO incus info "$C" >/dev/null 2>&1; then
  USE_INCUS=1
fi
run_target() {
  if [ "$USE_INCUS" = 1 ]; then
    $SUDO incus exec "$C" -- "$@" </dev/null
  else
    $SUDO "$@" </dev/null
  fi
}
`

const upgradeServerApply = fetchReleaseFile + upgradeHelpers + `
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fetch_release_file "$SUMS_URL" "$work/SHA256SUMS"
fetch_release_file "$DEB_URL" "$work/factory-server-linux-amd64.deb"
` + sumsLine + ` > "$work/want"
[ -s "$work/want" ] || { echo "SHA256SUMS does not list factory-server-linux-amd64.deb" >&2; exit 1; }
(cd "$work" && sha256sum -c --strict --quiet want) || { echo "the server package does not match SHA256SUMS" >&2; exit 1; }

if [ "$USE_INCUS" = 1 ]; then
  if [ "$($SUDO incus info "$C" 2>/dev/null | awk '/^Status:/ {print $2}')" != RUNNING ]; then
    $SUDO incus start "$C"
  fi
  run_target sh -c 'systemctl disable --now vibechat-server.service >/dev/null 2>&1 || true'
  $SUDO incus file push "$work/factory-server-linux-amd64.deb" "$C/root/factory-server.deb"
  run_target env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --reinstall /root/factory-server.deb >/dev/null
  run_target rm -f /root/factory-server.deb
else
  run_target sh -c 'systemctl disable --now vibechat-server.service >/dev/null 2>&1 || true'
  $SUDO env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --reinstall "$work/factory-server-linux-amd64.deb" >/dev/null
fi

run_target sh -c 'install -d -m 755 /etc/factory; touch /etc/factory/factory-server.env; grep -v "^FACTORY_LISTEN=" /etc/factory/factory-server.env > /etc/factory/factory-server.env.tmp || true; echo "FACTORY_LISTEN=127.0.0.1:18120" >> /etc/factory/factory-server.env.tmp; mv /etc/factory/factory-server.env.tmp /etc/factory/factory-server.env'
run_target systemctl daemon-reload >/dev/null 2>&1 || true
run_target systemctl enable -q factory-server.service >/dev/null 2>&1 || true
run_target systemctl restart factory-server.service

for _ in $(seq 1 100); do
  run_target curl -fsS -o /dev/null http://127.0.0.1:18120/v1/host/hello >/dev/null 2>&1 && exit 0
  sleep 0.3
done
echo "factory-server does not answer on 127.0.0.1:18120/v1/host/hello after upgrade" >&2
exit 1
`

const upgradeTokenCheck = upgradeHelpers + `
hdr="$(cat)"
run_target systemctl is-active -q factory-server.service || exit 3
if [ "$USE_INCUS" = 1 ]; then
  code="$(printf '%s\n' "$hdr" | $SUDO incus exec "$C" -- curl -s -o /dev/null -w '%{http_code}' -X POST -H @- http://127.0.0.1:18120/v1/auth/ticket)" || exit 3
else
  code="$(printf '%s\n' "$hdr" | curl -s -o /dev/null -w '%{http_code}' -X POST -H @- http://127.0.0.1:18120/v1/auth/ticket)" || exit 3
fi
case "$code" in 2??) exit 0 ;; esac
exit 3
`

// upgradeTokenApply issues a token, restarts factory-server so it loads the token,
// waits for hello, then prints the token new output on stdout and nothing else.
const upgradeTokenApply = upgradeHelpers + `
out="$(run_target runuser -u factory -- env FACTORY_DATA_DIR=/var/lib/factory factory-server token new --label desktop 2>/dev/null)" || exit 1
# factory-server loads tokens.json only at startup, so restart it to pick up the new token.
run_target systemctl restart factory-server.service >/dev/null 2>&1 || { echo "failed to restart factory-server after issuing a token" >&2; exit 1; }
ok=0
for _ in $(seq 1 100); do
  if run_target curl -fsS -o /dev/null http://127.0.0.1:18120/v1/host/hello >/dev/null 2>&1; then ok=1; break; fi
  sleep 0.3
done
[ "$ok" = 1 ] || { echo "factory-server does not answer on 127.0.0.1:18120/v1/host/hello after token restart" >&2; exit 1; }
printf '%s
' "$out"
`
