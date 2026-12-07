package backend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/soft-serve/pkg/ssrf"
)

// RemoteInfo is what a remote repository says about itself, beyond its git
// data: copied into an import so a mirror carries the upstream's name and
// description instead of asking for new ones.
type RemoteInfo struct {
	// Name is the repository's name, from the last part of the remote's
	// path, made fit for a Soft Serve name: "soft-serve" for
	// https://github.com/charmbracelet/soft-serve.git.
	Name string
	// ProjectName and Description come from the host's API, where it has
	// one this knows (GitHub, GitLab, Gitea and Forgejo, Soft Serve), and
	// are empty otherwise.
	ProjectName string
	Description string
	// Found reports whether the host's API answered, so an empty
	// Description means the upstream has none rather than that nothing
	// could be asked.
	Found bool
}

// remoteInfoClient makes the API requests. It refuses private and internal
// addresses and redirects, like webhooks; tests swap it for one that can
// reach a local server.
var remoteInfoClient = ssrf.NewSecureClient()

// remoteInfoTimeout bounds asking a host about a repository, all attempts
// together, so a slow or silent host can't hold up an import or a sync.
const remoteInfoTimeout = 8 * time.Second

// RemoteRepoName is the name a repository imported from remote takes when
// none is given: the last part of the remote's path, without ".git", with
// anything a name can't hold turned into "-". It is empty when the remote
// has no usable path.
func RemoteRepoName(remote string) string {
	_, p := splitRemote(remote)
	p = strings.TrimSuffix(strings.TrimRight(p, "/"), "/")
	base := path.Base("/" + p)
	for strings.HasSuffix(base, ".git") {
		base = strings.TrimSuffix(base, ".git")
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, base)
	name = strings.Trim(name, ".-")
	if name == "" || name == "/" {
		return ""
	}
	return name
}

// splitRemote is a remote's host and repository path (without leading
// slash), for URLs and scp-style "user@host:path" remotes alike.
func splitRemote(remote string) (host, p string) {
	remote = strings.TrimSpace(remote)
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Host, strings.TrimPrefix(u.Path, "/")
	}
	// scp syntax: [user@]host:path
	if i := strings.Index(remote, ":"); i > 0 && !strings.Contains(remote[:i], "/") {
		host = remote[:i]
		if j := strings.LastIndex(host, "@"); j >= 0 {
			host = host[j+1:]
		}
		return host, strings.TrimPrefix(remote[i+1:], "/")
	}
	return "", strings.TrimPrefix(remote, "/")
}

// RemoteInfo asks the host behind remote about the repository: its name
// always, and its project name and description when the host has an API
// this knows. It never fails; what it can't learn stays empty. Credentials
// in an http(s) remote are sent to the API as basic auth, as git would send
// them, so a private upstream can answer too.
func (d *Backend) RemoteInfo(ctx context.Context, remote string) RemoteInfo {
	info := RemoteInfo{Name: RemoteRepoName(remote)}
	if d.ImportsDisabledReason() != "" {
		return info
	}
	ctx, cancel := context.WithTimeout(ctx, remoteInfoTimeout)
	defer cancel()

	base, owner, repoPath, auth := remoteAPIBase(remote)
	if base == "" || repoPath == "" {
		return info
	}
	for _, try := range remoteAPIs(base, owner, repoPath) {
		var raw map[string]any
		if !getJSON(ctx, try.url, auth, &raw) {
			continue
		}
		pn, desc, ok := try.read(raw)
		if !ok {
			continue
		}
		info.ProjectName = strings.TrimSpace(pn)
		info.Description = strings.TrimSpace(desc)
		info.Found = true
		return info
	}
	return info
}

// remoteAPIBase is the https (or http, for an http remote) origin to ask,
// the owner (the path before the repository's last part) and the full
// repository path, and the credentials from the URL. ssh remotes are asked
// over https on the same host.
func remoteAPIBase(remote string) (base, owner, repoPath string, auth *url.Userinfo) {
	host, p := splitRemote(remote)
	if host == "" {
		return "", "", "", nil
	}
	scheme := "https"
	if u, err := url.Parse(strings.TrimSpace(remote)); err == nil && u.Scheme != "" {
		switch u.Scheme {
		case "http":
			scheme = "http"
			auth = u.User
		case "https":
			auth = u.User
		default:
			// ssh:// and git://: the API is on the same host over
			// https, without the ssh port.
			host = u.Hostname()
		}
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	if p == "" {
		return "", "", "", nil
	}
	if i := strings.LastIndex(p, "/"); i > 0 {
		owner = p[:i]
	}
	return scheme + "://" + host, owner, p, auth
}

type remoteAPI struct {
	url  string
	read func(map[string]any) (projectName, description string, ok bool)
}

// remoteAPIs are the requests to try, most likely first: GitHub's API is
// on its own host, and the rest are paths on the remote's host.
func remoteAPIs(base, owner, repoPath string) []remoteAPI {
	str := func(m map[string]any, k string) (string, bool) {
		v, ok := m[k]
		if !ok {
			return "", false
		}
		s, _ := v.(string) // null descriptions are empty
		return s, true
	}
	// GitHub, Gitea and Forgejo: {"full_name", "description"}, and no
	// display name apart from the repository's own.
	ghLike := func(m map[string]any) (string, string, bool) {
		if _, ok := str(m, "full_name"); !ok {
			return "", "", false
		}
		desc, ok := str(m, "description")
		return "", desc, ok
	}
	// GitLab: "name" is the project's display name.
	gitlab := func(m map[string]any) (string, string, bool) {
		if _, ok := str(m, "path_with_namespace"); !ok {
			return "", "", false
		}
		desc, _ := str(m, "description")
		name, _ := str(m, "name")
		return name, desc, true
	}
	// Soft Serve's own /v1/repos/{name}.
	softServe := func(m map[string]any) (string, string, bool) {
		if _, ok := str(m, "access"); !ok {
			return "", "", false
		}
		desc, _ := str(m, "description")
		pn, _ := str(m, "project_name")
		return pn, desc, true
	}

	u, _ := url.Parse(base)
	var apis []remoteAPI
	if u != nil && strings.EqualFold(u.Hostname(), "github.com") {
		if owner == "" {
			return nil
		}
		return []remoteAPI{{url: "https://api.github.com/repos/" + repoPath, read: ghLike}}
	}
	if owner != "" {
		apis = append(apis, remoteAPI{url: base + "/api/v1/repos/" + repoPath, read: ghLike})
	}
	apis = append(apis,
		remoteAPI{url: base + "/api/v4/projects/" + url.PathEscape(repoPath), read: gitlab},
		remoteAPI{url: base + "/v1/repos/" + repoPath, read: softServe},
	)
	return apis
}

// getJSON GETs u and decodes a JSON object from a 200 answer of at most
// 1 MiB, reporting whether it got one.
func getJSON(ctx context.Context, u string, auth *url.Userinfo, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "soft-serve")
	if auth != nil {
		pw, _ := auth.Password()
		req.SetBasicAuth(auth.Username(), pw)
	}
	resp, err := remoteInfoClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return false
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) == nil
}

// CopyRemoteInfo sets a repository's description and project name, as
// asked, from what the host behind remote says about it, leaving each as
// it is when the host has nothing for it. Failures are logged, not
// returned: the repository is fine without them.
func (d *Backend) CopyRemoteInfo(ctx context.Context, name, remote string, description, projectName bool) {
	if !description && !projectName {
		return
	}
	info := d.RemoteInfo(ctx, remote)
	if description && info.Description != "" {
		if err := d.SetDescription(ctx, name, info.Description); err != nil {
			d.logger.Warn("copying the remote's description", "repo", name, "err", err)
		}
	}
	if projectName && info.ProjectName != "" {
		if err := d.SetProjectName(ctx, name, info.ProjectName); err != nil {
			d.logger.Warn("copying the remote's project name", "repo", name, "err", err)
		}
	}
}
