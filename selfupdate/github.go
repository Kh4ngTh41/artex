// Ported from AntiFox (AGPL-3.0), selfupdate/github.go

package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const userAgent = "artex-selfupdate"

// githubAPI is the production API base. Tests point an Updater at a fake
// server through its fields; there is no environment override.
const githubAPI = "https://api.github.com"

// allowedHosts bounds every host the production upgrade path may reach; a
// redirect elsewhere fails. The second gate is the SHA256SUMS comparison.
var allowedHosts = map[string]bool{
	"api.github.com":                       true,
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
}

// githubURLCheck enforces HTTPS and the GitHub host allowlist.
func githubURLCheck(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("refusing non-HTTPS URL: %s://%s", u.Scheme, u.Host)
	}
	if !allowedHosts[strings.ToLower(u.Hostname())] {
		return fmt.Errorf("refusing non-GitHub host: %s", u.Hostname())
	}
	return nil
}

// Release is the part of a GitHub release the upgrade uses.
type Release struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Assets      []Asset   `json:"assets"`
}

// Asset is one file attached to a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// FindAsset finds an asset by name, ignoring case.
func (r *Release) FindAsset(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return Asset{}, false
}

// Updater fetches and stages releases of one repository. New builds the
// production one; tests fill the fields to use a fake release server.
type Updater struct {
	Repo     string
	APIBase  string
	Client   *http.Client
	CheckURL func(*url.URL) error
	// SmokeEnv is the environment of the smoke-test child; nil uses the
	// current environment.
	SmokeEnv []string
}

// New returns the production updater for repo: GitHub over verified TLS
// only, through ARTEX_UPDATE_PROXY or HTTPS_PROXY when set. It never reuses
// the default transport, so no InsecureSkipVerify set elsewhere applies.
func New(repo string, smokeEnv []string) *Updater {
	tr := &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second}
	proxy := strings.TrimSpace(os.Getenv("ARTEX_UPDATE_PROXY"))
	if proxy == "" {
		proxy = strings.TrimSpace(os.Getenv("HTTPS_PROXY"))
	}
	if proxy != "" {
		if pu, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	u := &Updater{Repo: repo, APIBase: githubAPI, CheckURL: githubURLCheck, SmokeEnv: smokeEnv}
	u.Client = &http.Client{
		Transport: tr,
		Timeout:   30 * time.Minute, // whole-archive download
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return u.CheckURL(req.URL)
		},
	}
	return u
}

func (u *Updater) checkURL(raw *url.URL) error {
	if u.CheckURL == nil {
		return nil
	}
	return u.CheckURL(raw)
}

// FetchLatest returns the latest published release (GitHub skips drafts and
// pre-releases for /releases/latest).
func (u *Updater) FetchLatest(ctx context.Context) (*Release, error) {
	endpoint := strings.TrimRight(u.APIBase, "/") + "/repos/" + u.Repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if err := u.checkURL(req.URL); err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach GitHub (set ARTEX_UPDATE_PROXY to use a proxy): %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, fmt.Errorf("GitHub API rate limit reached (60 requests per hour without a token), try again later")
	case http.StatusNotFound:
		return nil, fmt.Errorf("repository %s has no published release", u.Repo)
	default:
		return nil, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	var rel Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("parse release: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, fmt.Errorf("release has no tag")
	}
	return &rel, nil
}
