package managed

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildytech/vibechat-desktop/internal/privfile"
)

// AdminFile is where the server keeps the cluster admin URL: <data>/secrets/postgres-admin-url (0600, set with
// `vibechat-server set-postgres-admin`, read from stdin; never from argv).
func AdminFile(dataDir string) string { return filepath.Join(dataDir, "secrets", "postgres-admin-url") }

// LoadAdmin reads the admin URL ("" when it is not set; an error when the file is not private or not a URL).
func LoadAdmin(path string) (string, error) {
	raw, err := privfile.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(raw))
	if v == "" {
		return "", nil
	}
	if _, err := ParseAdmin(v); err != nil {
		return "", err
	}
	return v, nil
}

// StoreAdmin saves the admin URL (checked, 0600).
func StoreAdmin(path, v string) error {
	v = strings.TrimSpace(v)
	if _, err := ParseAdmin(v); err != nil {
		return err
	}
	return privfile.Write(path, []byte(v+"\n"))
}

// Secrets keeps the projects' own URLs, one 0600 file per project id under Dir (the server's data folder, which
// project tools and the agent never see).
type Secrets struct{ Dir string }

func (s Secrets) file(projectID string) (string, error) {
	if _, err := Name(projectID); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, projectID+".url"), nil
}

// Put stores a project's URL.
func (s Secrets) Put(projectID, dsn string) error {
	f, err := s.file(projectID)
	if err != nil {
		return err
	}
	return privfile.Write(f, []byte(dsn+"\n"))
}

// Get answers a project's URL ("" when there is none).
func (s Secrets) Get(projectID string) (string, error) {
	f, err := s.file(projectID)
	if err != nil {
		return "", err
	}
	raw, err := privfile.Read(f)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// Forget removes a project's URL.
func (s Secrets) Forget(projectID string) error {
	f, err := s.file(projectID)
	if err != nil {
		return err
	}
	if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
