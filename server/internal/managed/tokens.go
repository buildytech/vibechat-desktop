package managed

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TokenPrefix starts every site API token of both managed starters: "bty_" + a 10-character lookup prefix + "_" +
// a 40-character secret. The site stores only the SHA-256 (hex) of the whole token in api_tokens.
const TokenPrefix = "bty_"

// TokenShaped reports whether secret has the form of a site API token (no database access).
func TokenShaped(secret string) bool {
	rest, ok := strings.CutPrefix(secret, TokenPrefix)
	if !ok || len(rest) != 51 || rest[10] != '_' {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if i != 10 && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// TokenActive reports whether secret is an active (known, not revoked, not expired) API token of the site whose
// database is dsn. It only reads api_tokens; the site itself still checks the token and its scopes on every request.
// Errors never carry the DSN or the secret.
func TokenActive(ctx context.Context, dsn, secret string) (bool, error) {
	if !TokenShaped(secret) {
		return false, nil
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return false, errors.New("the project's database URL could not be parsed")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return false, errors.New("could not connect to the project's database")
	}
	defer conn.Close(context.Background())
	var hash, expires string
	var revoked *string
	err = conn.QueryRow(cctx, `SELECT token_hash, expires_at, revoked_at FROM api_tokens WHERE prefix = $1`, secret[:len(TokenPrefix)+10]).
		Scan(&hash, &expires, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("could not read the project's API tokens")
	}
	sum := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare([]byte(hash), []byte(hex.EncodeToString(sum[:]))) != 1 {
		return false, nil
	}
	if revoked != nil && *revoked != "" {
		return false, nil
	}
	return expires > time.Now().UTC().Format("2006-01-02T15:04:05Z"), nil
}
