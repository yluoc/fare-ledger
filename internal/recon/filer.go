package recon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Issue struct {
	Title  string
	Body   string
	Labels []string
}

// Filer files an issue and returns a reference to it (a URL or a path).
type Filer interface {
	File(ctx context.Context, is Issue) (string, error)
}

// DirFiler writes each issue as a Markdown file. It is the default, and the
// tests and the demo use it.
type DirFiler struct{ Dir string }

func (f DirFiler) File(_ context.Context, is Issue) (string, error) {
	if err := os.MkdirAll(f.Dir, 0o755); err != nil {
		return "", err
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(is.Title))
	if len(name) > 80 {
		name = name[:80]
	}
	path := filepath.Join(f.Dir, name+".md")
	body := fmt.Sprintf("# %s\n\nLabels: %s\n\n%s", is.Title, strings.Join(is.Labels, ", "), is.Body)
	return path, os.WriteFile(path, []byte(body), 0o644)
}

// GitHubFiler opens a GitHub issue through the REST API.
type GitHubFiler struct {
	Repo    string // owner/name
	Token   string
	BaseURL string // default https://api.github.com
	Client  *http.Client
}

func (f GitHubFiler) File(ctx context.Context, is Issue) (string, error) {
	base := f.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	cl := f.Client
	if cl == nil {
		cl = &http.Client{Timeout: 30 * time.Second}
	}
	body, err := json.Marshal(map[string]any{"title": is.Title, "body": is.Body, "labels": is.Labels})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/repos/"+f.Repo+"/issues", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+f.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("github: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var out struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return "", err
	}
	return out.HTMLURL, nil
}
