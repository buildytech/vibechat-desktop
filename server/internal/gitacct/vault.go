// Package gitacct keeps the owner's git accounts (personal access tokens of GitHub, GitVerse and GitLab) and talks to
// the providers' APIs (ADR 0021).
//
// A token is sealed with AES-256-GCM under a random key of its own file (vault.key, 0600 in a 0700 folder) before it
// is written to accounts.json, so a copy of the state, a backup or an export of the data folder without that key does
// not carry usable tokens. The token never leaves this package except as the value of an HTTP Authorization header
// (Header) handed to git through the environment of one git process; it is never answered to the UI, logged, put on a
// command line, into a remote URL or into a repository config.
package gitacct

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// Account is one saved git account. Sealed is the encrypted token; it is never put into an answer (Public).
type Account struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	BaseURL   string    `json:"baseUrl,omitempty"`
	Login     string    `json:"login,omitempty"`
	Name      string    `json:"name,omitempty"`
	UserID    string    `json:"userId,omitempty"`
	Scopes    []string  `json:"scopes,omitempty"`
	ExpiresAt string    `json:"expiresAt,omitempty"`
	Note      string    `json:"note,omitempty"`
	Hint      string    `json:"hint,omitempty"` // last 4 characters of the token, for the masked display
	CreatedAt time.Time `json:"createdAt"`
	CheckedAt time.Time `json:"checkedAt"`
	CheckErr  string    `json:"checkError,omitempty"`
	Sealed    string    `json:"sealed"`
}

// Public is the account as the UI sees it: no token, a masked hint only.
func (a Account) Public() map[string]any {
	out := map[string]any{
		"id": a.ID, "provider": a.Provider, "login": a.Login, "name": a.Name, "scopes": a.Scopes,
		"token": "\u2022\u2022\u2022\u2022" + a.Hint, "createdAt": a.CreatedAt, "checkedAt": a.CheckedAt,
	}
	if out["scopes"] == nil {
		out["scopes"] = []string{}
	}
	if a.BaseURL != "" {
		out["baseUrl"] = a.BaseURL
	}
	if a.ExpiresAt != "" {
		out["expiresAt"] = a.ExpiresAt
	}
	if a.Note != "" {
		out["note"] = a.Note
	}
	if a.CheckErr != "" {
		out["checkError"] = a.CheckErr
	}
	return out
}

// ErrNotFound is an unknown account id.
var ErrNotFound = errors.New("no such git account")

// Vault is the accounts file and its key.
type Vault struct {
	mu   sync.Mutex
	dir  string
	aead cipher.AEAD
}

// Open opens (and creates) the vault in dir: dir/vault.key and dir/accounts.json.
func Open(dir string) (*Vault, error) { return OpenWithKey(dir, "") }

// OpenWithKey is Open with the key given as 64 hex characters (the VIBECHAT_GITVAULT_KEY credential file, outside
// the data folder, so a backup of the data folder alone cannot open the tokens); "" = dir/vault.key, made on first use.
func OpenWithKey(dir, hexKey string) (*Vault, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, "vault.key")
	var raw []byte
	var err error
	if hexKey != "" {
		raw = []byte(hexKey)
		keyPath = "VIBECHAT_GITVAULT_KEY"
	} else {
		raw, err = privfile.Read(keyPath)
	}
	var key []byte
	switch {
	case errors.Is(err, os.ErrNotExist):
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := privfile.Write(keyPath, []byte(hex.EncodeToString(key)+"\n")); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		key, err = hex.DecodeString(string(trimNL(raw)))
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("%s is not a 32-byte hex key", keyPath)
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{dir: dir, aead: aead}, nil
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

func (v *Vault) file() string { return filepath.Join(v.dir, "accounts.json") }

func (v *Vault) load() (map[string]Account, error) {
	raw, err := privfile.Read(v.file())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Account{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f struct {
		Accounts map[string]Account `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("%s: %v", v.file(), err)
	}
	if f.Accounts == nil {
		f.Accounts = map[string]Account{}
	}
	return f.Accounts, nil
}

func (v *Vault) save(all map[string]Account) error {
	raw, err := json.MarshalIndent(map[string]any{"accounts": all}, "", "  ")
	if err != nil {
		return err
	}
	return privfile.Write(v.file(), append(raw, '\n'))
}

func (v *Vault) seal(id, token string) (string, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := v.aead.Seal(nonce, nonce, []byte(token), []byte(id))
	return base64.StdEncoding.EncodeToString(out), nil
}

func (v *Vault) open(a Account) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(a.Sealed)
	if err != nil || len(raw) < v.aead.NonceSize() {
		return "", errors.New("the saved token is unreadable: add the account again")
	}
	n := v.aead.NonceSize()
	plain, err := v.aead.Open(nil, raw[:n], raw[n:], []byte(a.ID))
	if err != nil {
		return "", errors.New("the saved token cannot be decrypted (was vault.key replaced?): add the account again")
	}
	return string(plain), nil
}

// NewID is a random account id.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "ga_" + hex.EncodeToString(b)
}

// List answers the accounts, oldest first.
func (v *Vault) List() ([]Account, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	all, err := v.load()
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(all))
	for _, a := range all {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// Get answers one account.
func (v *Vault) Get(id string) (Account, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	all, err := v.load()
	if err != nil {
		return Account{}, err
	}
	a, ok := all[id]
	if !ok {
		return Account{}, ErrNotFound
	}
	return a, nil
}

// Put saves a (a new token when token != "", else the saved one stays).
func (v *Vault) Put(a Account, token string) (Account, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	all, err := v.load()
	if err != nil {
		return Account{}, err
	}
	if token != "" {
		s, err := v.seal(a.ID, token)
		if err != nil {
			return Account{}, err
		}
		a.Sealed = s
		if len(token) >= 8 {
			a.Hint = token[len(token)-4:]
		}
	} else if old, ok := all[a.ID]; ok {
		a.Sealed, a.Hint = old.Sealed, old.Hint
	} else {
		return Account{}, errors.New("a new account needs a token")
	}
	all[a.ID] = a
	return a, v.save(all)
}

// Token answers the account and its token.
func (v *Vault) Token(id string) (Account, string, error) {
	a, err := v.Get(id)
	if err != nil {
		return a, "", err
	}
	t, err := v.open(a)
	return a, t, err
}

// Delete forgets an account (no error when it was not there).
func (v *Vault) Delete(id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	all, err := v.load()
	if err != nil {
		return err
	}
	delete(all, id)
	return v.save(all)
}
