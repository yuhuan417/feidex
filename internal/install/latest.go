package install

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const defaultAGYReleaseURL = "https://api.github.com/repos/google-antigravity/antigravity-cli/releases/latest"

// agyLatestVersionLookup is a seam so tests can avoid a real GitHub request.
var agyLatestVersionLookup = func(ctx context.Context) (string, error) {
	return fetchGitHubLatestReleaseVersion(ctx, defaultAGYReleaseURL, nil)
}

func fetchGitHubLatestReleaseVersion(ctx context.Context, releaseURL string, client *http.Client) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "feidex")
	if token := FirstNonEmpty(os.Getenv("GITHUB_TOKEN"), os.Getenv("GH_TOKEN")); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github releases returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", err
	}
	version := strings.TrimPrefix(strings.TrimSpace(payload.TagName), "v")
	if version == "" {
		return "", fmt.Errorf("github release response missing tag_name")
	}
	return version, nil
}
