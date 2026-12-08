package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/buildytech/vibechat-desktop/server/internal/managed/pgtest"
)

func TestTokenShaped(t *testing.T) {
	good := "bty_" + strings.Repeat("a", 10) + "_" + strings.Repeat("0", 40)
	if !TokenShaped(good) {
		t.Fatal("a well-formed token")
	}
	for _, bad := range []string{"", "bty_", good + "x", strings.Replace(good, "_0", "-0", 1), strings.ToUpper(good), "xyz_" + good[4:], good[:20] + "'" + good[21:]} {
		if TokenShaped(bad) {
			t.Fatalf("shaped: %q", bad)
		}
	}
	// A malformed token never reaches the database.
	if ok, err := TokenActive(context.Background(), "postgres://u:p@127.0.0.1:1/x", "bty_nope"); ok || err != nil {
		t.Fatalf("malformed: %v %v", ok, err)
	}
}

// TokenActive reads the site's api_tokens the way both starters write it: the SHA-256 of the whole token, text stamps.
func TestTokenActiveReadsTheSiteTokens(t *testing.T) {
	ctx := context.Background()
	admin := pgtest.Admin(t)
	id := newID(t, "70c1")
	_ = Drop(ctx, admin, id)
	dsn, err := Provision(ctx, admin, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Drop(context.Background(), admin, id) })
	mk := func(p string) string { return "bty_" + p + "_" + strings.Repeat("s", 40) }
	live, revoked, expired, unknown := mk("aaaaaaaaaa"), mk("bbbbbbbbbb"), mk("cccccccccc"), mk("dddddddddd")
	hash := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
	exec1(t, dsn,
		`CREATE TABLE api_tokens (id text primary key, name text, prefix text unique, token_hash text, scopes text default '[]', expires_at text, revoked_at text, last_used_at text, created_at text)`,
		`INSERT INTO api_tokens VALUES ('1','a','bty_aaaaaaaaaa','`+hash(live)+`','[]','2999-01-01T00:00:00Z',NULL,NULL,'x')`,
		`INSERT INTO api_tokens VALUES ('2','b','bty_bbbbbbbbbb','`+hash(revoked)+`','[]','2999-01-01T00:00:00Z','2026-01-01T00:00:00Z',NULL,'x')`,
		`INSERT INTO api_tokens VALUES ('3','c','bty_cccccccccc','`+hash(expired)+`','[]','2000-01-01T00:00:00Z',NULL,NULL,'x')`,
	)
	for tok, want := range map[string]bool{live: true, revoked: false, expired: false, unknown: false, "bty_aaaaaaaaaa_" + strings.Repeat("t", 40): false} {
		got, err := TokenActive(ctx, dsn, tok)
		if err != nil || got != want {
			t.Fatalf("%s: %v %v, want %v", tok[:15], got, err, want)
		}
	}
	if _, err := TokenActive(ctx, "postgres://nobody:secret-pass@127.0.0.1:1/none", live); err == nil || strings.Contains(err.Error(), "secret-pass") {
		t.Fatalf("unreachable database: %v", err)
	}
}
