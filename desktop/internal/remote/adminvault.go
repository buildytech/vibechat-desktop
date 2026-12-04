package remote

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// The admin key vault (ADR 0006): one ed25519 key per server for root, separate from the app's tunnel key. The
// private key (OpenSSH PEM) is age-encrypted to an X25519 identity that lives in the OS keychain (CredAdminVault), so
// the files on disk are useless without this user's keychain, and the tunnel key item never holds it.
//
//	<data>/admin-keys/<server>.age   the private key, age (X25519), 0600
//	<data>/admin-keys/<server>.json  the public line, where it came from, the last check (no secret), 0600

// CredAdminVault is the keychain item with the vault's age identity (AGE-SECRET-KEY-1…).
const CredAdminVault = "ADMIN_VAULT_IDENTITY"

// adminKeyComment ends the admin key's public line in root's authorized_keys.
const adminKeyComment = "vibechat-admin"

// Admin key sources (DesktopAdminKeySchema.source).
const (
	AdminSourceWizard = "wizard"
	AdminSourceAdded  = "added"
)

// adminMeta is <server>.json.
type adminMeta struct {
	Address   string `json:"address"`
	PublicKey string `json:"publicKey"`
	Source    string `json:"source"`
	CreatedAt int64  `json:"createdAt"`
	// CheckedAt: the last root sign-in with the key that worked (Unix ms), 0 = never.
	CheckedAt int64 `json:"checkedAt,omitempty"`
	// Problem: the last check or handoff failed (never a secret).
	Problem string `json:"problem,omitempty"`
	// Handoff (source added): where the server keeps the public line and the sha256 the console command checks.
	HandoffPath   string `json:"handoffPath,omitempty"`
	HandoffSHA256 string `json:"handoffSha256,omitempty"`
}

type adminVault struct {
	dir   string // <data>/admin-keys
	creds Creds
}

// serverFileName is a file name for a server address ("203.0.113.5", "host:2222", "[2001:db8::1]:22").
func serverFileName(address string) string {
	a := strings.ToLower(strings.TrimSpace(address))
	b := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		}
		return '_'
	}, a)
	b = strings.Trim(b, ".")
	if b == "" {
		b = "server"
	}
	return b
}

func (v adminVault) paths(address string) (keyFile, metaFile string) {
	base := filepath.Join(v.dir, serverFileName(address))
	return base + ".age", base + ".json"
}

// meta answers the saved metadata of address, nil when there is no admin key for it.
func (v adminVault) meta(address string) (*adminMeta, error) {
	_, mf := v.paths(address)
	raw, err := privfile.Read(mf)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m adminMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", mf, err)
	}
	if m.PublicKey == "" {
		return nil, nil
	}
	return &m, nil
}

func (v adminVault) saveMeta(m *adminMeta) error {
	_, mf := v.paths(m.Address)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return privfile.Write(mf, append(raw, '\n'))
}

// identity is the vault's age identity from the keychain; with create a new one is made when there is none.
func (v adminVault) identity(create bool) (*age.X25519Identity, error) {
	raw, err := v.creds.Get(CredAdminVault)
	switch {
	case err == nil:
		id, perr := age.ParseX25519Identity(strings.TrimSpace(raw))
		if perr != nil {
			return nil, errors.New("the admin key vault's key in the system keychain is unreadable")
		}
		return id, nil
	case !errors.Is(err, ErrNoCred):
		return nil, fmt.Errorf("system keychain: %w", err)
	case !create:
		return nil, errors.New("the admin key vault's key is not in this user's system keychain (another computer or user?)")
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	if err := v.creds.Set(CredAdminVault, id.String()); err != nil {
		return nil, fmt.Errorf("system keychain: %w", err)
	}
	return id, nil
}

// ensure answers the admin key of address, making one (source) when there is none. A key that exists keeps its
// source and checks.
func (v adminVault) ensure(address, source string) (*adminMeta, error) {
	m, err := v.meta(address)
	if err != nil || m != nil {
		// An existing key is kept as it is (a locked keychain must never replace a working admin key).
		return m, err
	}
	id, err := v.identity(true)
	if err != nil {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, adminKeyComment)
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(block)
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, id.Recipient())
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(pemBytes); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	clear(pemBytes)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, err
	}
	kf, _ := v.paths(address)
	if err := privfile.Write(kf, sealed.Bytes()); err != nil {
		return nil, err
	}
	m = &adminMeta{
		Address: strings.TrimSpace(address), PublicKey: adminLine(signer.PublicKey()), Source: source,
		CreatedAt: time.Now().UnixMilli(),
	}
	if err := v.saveMeta(m); err != nil {
		return nil, err
	}
	return m, nil
}

// adminLine is the admin key's authorized_keys line.
func adminLine(pub ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " " + adminKeyComment
}

// privatePEM opens the vault entry of address: the OpenSSH PEM of the private key. The caller clears it.
func (v adminVault) privatePEM(address string) ([]byte, error) {
	m, err := v.meta(address)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("there is no admin key for " + address)
	}
	id, err := v.identity(false)
	if err != nil {
		return nil, err
	}
	kf, _ := v.paths(address)
	sealed, err := privfile.Read(kf)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(sealed), id)
	if err != nil {
		return nil, fmt.Errorf("the admin key vault does not open: %w", err)
	}
	pemBytes, err := io.ReadAll(io.LimitReader(r, 64<<10))
	if err != nil {
		return nil, err
	}
	s, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		clear(pemBytes)
		return nil, errors.New("the admin key in the vault is unreadable")
	}
	if adminLine(s.PublicKey()) != m.PublicKey {
		clear(pemBytes)
		return nil, errors.New("the admin key in the vault does not match its public line")
	}
	return pemBytes, nil
}

// signer is the admin key of address for an SSH sign-in.
func (v adminVault) signer(address string) (ssh.Signer, error) {
	pemBytes, err := v.privatePEM(address)
	if err != nil {
		return nil, err
	}
	defer clear(pemBytes)
	return ssh.ParsePrivateKey(pemBytes)
}

// handoffSHA256 is the sha256 (hex) of the file the server writes for a public line (the line and a newline).
func handoffSHA256(line string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(line) + "\n"))
	return hex.EncodeToString(sum[:])
}
