package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// The setup wizard installs the vibechat-server .deb of the app's own version (ReleaseURLs). A v* tag exists before the
// release job has uploaded the assets, so between the tag and the published release that download is a 404. Before the
// server step the app asks the GitHub API whether the release of the tag is published and lists the .deb and
// SHA256SUMS, and otherwise stops with a plain message.

const releaseAPI = "https://api.github.com"

var githubReleaseURLRe = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/releases/download/(v[0-9]+\.[0-9]+\.[0-9]+)/([^/?#]+)$`)

type releaseState int

const (
	releaseUnknown releaseState = iota // not a GitHub release URL, or the API could not be asked: the script decides
	releasePublished
	releaseMissing
)

func releaseTagOf(sumsURL string) (repo, tag string, ok bool) {
	m := githubReleaseURLRe.FindStringSubmatch(sumsURL)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// checkReleasePublished asks GET /repos/{repo}/releases/tags/{tag}. Only a definitive answer counts: 404 (no release
// for the tag), or 200 with draft=false and both assets listed.
func checkReleasePublished(ctx context.Context, api, repo, tag string, want ...string) releaseState {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/repos/"+repo+"/releases/tags/"+tag, nil)
	if err != nil {
		return releaseUnknown
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return releaseUnknown
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return releaseMissing
	}
	if resp.StatusCode != http.StatusOK {
		return releaseUnknown
	}
	var rel struct {
		Draft  bool `json:"draft"`
		Assets []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return releaseUnknown
	}
	if rel.Draft {
		return releaseMissing
	}
	for _, w := range want {
		found := false
		for _, a := range rel.Assets {
			if a.Name == w {
				found = true
			}
		}
		if !found {
			return releaseMissing
		}
	}
	return releasePublished
}

func notPublishedMessage(tag string) string {
	return fmt.Sprintf("release %s is not published yet (its files are not on GitHub); retry in a few minutes", tag)
}

// releaseGate wraps the server step's check: a definitive "not published" stops the step before the host downloads.
func (w *wizard) releaseGate(next func(context.Context) (bool, error)) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		repo, tag, ok := releaseTagOf(w.cfg.SumsURL)
		if ok {
			api := w.releaseAPI
			if api == "" {
				api = releaseAPI
			}
			if checkReleasePublished(ctx, api, repo, tag, "vibechat-server-linux-amd64.deb", "SHA256SUMS") == releaseMissing {
				return false, errors.New(notPublishedMessage(tag))
			}
		}
		return next(ctx)
	}
}
