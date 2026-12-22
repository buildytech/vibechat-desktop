package provision

import (
	"context"
	"strings"
	"testing"
)

func TestParseTokenOutput(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		err  bool
	}{
		{"multiline", "id=tok_1 label=desktop scopes=*\ntoken=fsec_abc123\n", "fsec_abc123", false},
		{"singleline", "fsec_single\n", "fsec_single", false},
		{"empty", "  \n ", "", true},
		{"spaces", "not a token", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTokenOutput(tc.in)
			if tc.err {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLatestReleaseURLs(t *testing.T) {
	deb, sums := LatestReleaseURLs()
	if deb != "https://github.com/buildytech/factory/releases/latest/download/factory-server-linux-amd64.deb" {
		t.Fatalf("unexpected deb url: %s", deb)
	}
	if sums != "https://github.com/buildytech/factory/releases/latest/download/SHA256SUMS" {
		t.Fatalf("unexpected sums url: %s", sums)
	}
	d2, s2 := ReleaseURLs("")
	if d2 != deb || s2 != sums {
		t.Fatalf("ReleaseURLs empty = %s, %s", d2, s2)
	}
	d3, s3 := ReleaseURLs("latest")
	if d3 != deb || s3 != sums {
		t.Fatalf("ReleaseURLs latest = %s, %s", d3, s3)
	}
}

type upgradeFakeRunner struct {
	scripts []string
	tokenOK bool
}

func (f *upgradeFakeRunner) Run(_ context.Context, s string, _ []byte) (Result, error) {
	f.scripts = append(f.scripts, s)
	if strings.Contains(s, "# vibechat-step:token:upgrade-check") {
		if f.tokenOK {
			return Result{Code: 0}, nil
		}
		return Result{Code: 3}, nil
	}
	if strings.Contains(s, "# vibechat-step:token:upgrade-apply") {
		return Result{Code: 0, Stdout: []byte("id=tok_1 label=desktop scopes=*\ntoken=fsec_new_token\n")}, nil
	}
	return Result{Code: 0}, nil
}

func TestUpgradeMigratesLegacyAndIssuesToken(t *testing.T) {
	fr := &upgradeFakeRunner{tokenOK: false}
	var savedToken string
	var verified bool
	states := map[string]string{}
	err := Upgrade(context.Background(), UpgradeConfig{
		DebURL:  "https://example.test/factory-server-linux-amd64.deb",
		SumsURL: "https://example.test/SHA256SUMS",
	}, UpgradeHooks{
		Connect:  func(context.Context) (Runner, error) { return fr, nil },
		TokenGet: func() string { return "old-vibechat-token" },
		TokenSet: func(tok string) error { savedToken = tok; return nil },
		Verify:   func(context.Context) error { verified = true; return nil },
		Progress: func(step, state, _ string) { states[step] = state },
	})
	if err != nil {
		t.Fatalf("Upgrade failed: %v", err)
	}
	if savedToken != "fsec_new_token" {
		t.Fatalf("savedToken = %q, want fsec_new_token", savedToken)
	}
	if !verified {
		t.Fatal("Verify hook was not called")
	}
	for _, step := range UpgradeSteps {
		if states[step] != Done {
			t.Fatalf("step %s state = %q, want %q", step, states[step], Done)
		}
	}
	if len(fr.scripts) < 3 {
		t.Fatalf("expected >= 3 scripts, got %d", len(fr.scripts))
	}
	srvScript := fr.scripts[0]
	for _, want := range []string{
		"systemctl disable --now vibechat-server.service",
		"FACTORY_LISTEN=127.0.0.1:18120",
		"systemctl restart factory-server.service",
		"http://127.0.0.1:18120/v1/host/hello",
	} {
		if !strings.Contains(srvScript, want) {
			t.Errorf("server upgrade script missing %q", want)
		}
	}
}

func TestUpgradeSkipsTokenWhenValid(t *testing.T) {
	fr := &upgradeFakeRunner{tokenOK: true}
	states := map[string]string{}
	err := Upgrade(context.Background(), UpgradeConfig{
		DebURL:  "https://example.test/factory-server-linux-amd64.deb",
		SumsURL: "https://example.test/SHA256SUMS",
	}, UpgradeHooks{
		Connect:  func(context.Context) (Runner, error) { return fr, nil },
		TokenGet: func() string { return "valid-token" },
		TokenSet: func(string) error { t.Fatal("TokenSet should not be called"); return nil },
		Verify:   func(context.Context) error { return nil },
		Progress: func(step, state, _ string) { states[step] = state },
	})
	if err != nil {
		t.Fatalf("Upgrade failed: %v", err)
	}
	if states[StepToken] != Skipped {
		t.Fatalf("token step state = %q, want %q", states[StepToken], Skipped)
	}
}

func TestUpgradeTokenApplyRestartsAfterTokenNew(t *testing.T) {
	s := upgradeTokenApply
	iNew := strings.Index(s, "factory-server token new --label desktop")
	iRestart := strings.Index(s, "systemctl restart factory-server.service >/dev/null 2>&1")
	iHello := strings.Index(s, "http://127.0.0.1:18120/v1/host/hello >/dev/null 2>&1")
	iPrint := strings.LastIndex(s, "printf")
	if iNew < 0 || iRestart < 0 || iHello < 0 || iPrint < 0 {
		t.Fatalf("token apply script missing steps: new=%d restart=%d hello=%d print=%d", iNew, iRestart, iHello, iPrint)
	}
	if !(iNew < iRestart && iRestart < iHello && iHello < iPrint) {
		t.Fatalf("wrong order: new=%d restart=%d hello=%d print=%d", iNew, iRestart, iHello, iPrint)
	}
	tok, err := ParseTokenOutput("id=tok_1 label=desktop scopes=*\ntoken=fsec_new_token\n")
	if err != nil || tok != "fsec_new_token" {
		t.Fatalf("ParseTokenOutput = %q, %v", tok, err)
	}
}
