package backend

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/matryer/is"
)

func TestRemoteRepoName(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/charmbracelet/soft-serve.git":  "soft-serve",
		"https://github.com/charmbracelet/soft-serve":      "soft-serve",
		"https://github.com/charmbracelet/soft-serve.git/": "soft-serve",
		"https://user:tok@example.com/a/b/c.git":           "c",
		"git@github.com:charmbracelet/soft-serve.git":      "soft-serve",
		"ssh://git@example.com:2222/team/My Repo.git":      "My-Repo",
		"ssh://git@example.com:2222/team/My%20Repo.git":    "My-Repo",
		"https://example.com/proj.git.git":                 "proj",
		"https://example.com/":                             "",
		"https://example.com":                              "",
		"https://example.com/..":                           "",
	} {
		if got := RemoteRepoName(remote); got != want {
			t.Errorf("RemoteRepoName(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestRemoteAPIsGitHub(t *testing.T) {
	base, owner, p, _ := remoteAPIBase("git@github.com:charmbracelet/soft-serve.git")
	apis := remoteAPIs(base, owner, p)
	if len(apis) != 1 || apis[0].url != "https://api.github.com/repos/charmbracelet/soft-serve" {
		t.Errorf("GitHub over ssh asks %+v", apis)
	}
	base, owner, p, _ = remoteAPIBase("ssh://git@git.example.com:2222/team/proj.git")
	if base != "https://git.example.com" || owner != "team" || p != "team/proj" {
		t.Errorf("ssh:// remote: %q %q %q", base, owner, p)
	}
}

// fakeForge answers like one kind of host at the given paths, and counts
// the requests and the credentials it saw.
func fakeForge(t *testing.T, routes map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		seen = append(seen, r.URL.EscapedPath()+" "+u+":"+p)
		body, ok := routes[r.URL.EscapedPath()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	// The real client refuses loopback addresses.
	old := remoteInfoClient
	remoteInfoClient = srv.Client()
	t.Cleanup(func() { remoteInfoClient = old })
	return srv, &seen
}

func TestRemoteInfo(t *testing.T) {
	be, _ := newTestBackend(t)
	ctx := context.Background()

	t.Run("gitea", func(t *testing.T) {
		is := is.New(t)
		srv, seen := fakeForge(t, map[string]string{
			"/api/v1/repos/team/proj": `{"full_name":"team/proj","description":"A Gitea project"}`,
		})
		info := be.RemoteInfo(ctx, strings.Replace(srv.URL, "http://", "http://bob:secret@", 1)+"/team/proj.git")
		is.Equal(info, RemoteInfo{Name: "proj", Description: "A Gitea project", Found: true})
		is.Equal((*seen)[0], "/api/v1/repos/team/proj bob:secret") // credentials go along, as git sends them
	})

	t.Run("gitlab", func(t *testing.T) {
		is := is.New(t)
		srv, _ := fakeForge(t, map[string]string{
			"/api/v4/projects/group%2Fsub%2Fproj": `{"path_with_namespace":"group/sub/proj","name":"Proj Display","description":"From GitLab"}`,
		})
		info := be.RemoteInfo(ctx, srv.URL+"/group/sub/proj.git")
		is.Equal(info, RemoteInfo{Name: "proj", ProjectName: "Proj Display", Description: "From GitLab", Found: true})
	})

	t.Run("soft serve", func(t *testing.T) {
		is := is.New(t)
		srv, _ := fakeForge(t, map[string]string{
			"/v1/repos/icecream": `{"name":"icecream","project_name":"Ice Cream","description":"Soft serve","access":"read-only"}`,
		})
		info := be.RemoteInfo(ctx, srv.URL+"/icecream.git")
		is.Equal(info, RemoteInfo{Name: "icecream", ProjectName: "Ice Cream", Description: "Soft serve", Found: true})
	})

	t.Run("no description", func(t *testing.T) {
		is := is.New(t)
		srv, _ := fakeForge(t, map[string]string{
			"/api/v1/repos/team/proj": `{"full_name":"team/proj","description":null}`,
		})
		info := be.RemoteInfo(ctx, srv.URL+"/team/proj")
		is.Equal(info, RemoteInfo{Name: "proj", Found: true})
	})

	t.Run("plain git host", func(t *testing.T) {
		is := is.New(t)
		srv, seen := fakeForge(t, map[string]string{
			// JSON, but not a repository.
			"/v1/repos/team/proj": `{"message":"hello"}`,
		})
		info := be.RemoteInfo(ctx, srv.URL+"/team/proj.git")
		is.Equal(info, RemoteInfo{Name: "proj"})
		is.Equal(len(*seen), 3) // Gitea, GitLab, Soft Serve
	})

	t.Run("imports off", func(t *testing.T) {
		is := is.New(t)
		srv, seen := fakeForge(t, map[string]string{
			"/api/v1/repos/team/proj": `{"full_name":"team/proj","description":"x"}`,
		})
		old := be.importGate
		be.importGate = func() string { return "git is too old" }
		t.Cleanup(func() { be.importGate = old })
		info := be.RemoteInfo(ctx, srv.URL+"/team/proj.git")
		is.Equal(info, RemoteInfo{Name: "proj"})
		is.Equal(len(*seen), 0)
	})
}

// An import copies what the upstream reports into what it wasn't given,
// and a mirror's sync keeps them in step.
func TestCopyAndFollowRemoteInfo(t *testing.T) {
	is := is.New(t)
	be, _ := newTestBackend(t)
	ctx := context.Background()
	routes := map[string]string{
		"/v1/repos/up": `{"name":"up","project_name":"Up","description":"First","access":"read-only"}`,
	}
	srv, _ := fakeForge(t, routes)
	remote := srv.URL + "/up.git"

	_, err := be.CreateRepository(ctx, "kept", nil, proto.RepositoryOptions{Description: "Mine"})
	is.NoErr(err)
	be.CopyRemoteInfo(ctx, "kept", remote, false, true) // the description was given
	r, err := be.Repository(ctx, "kept")
	is.NoErr(err)
	is.Equal(r.Description(), "Mine")
	is.Equal(r.ProjectName(), "Up")

	_, err = be.CreateRepository(ctx, "mirror", nil, proto.RepositoryOptions{})
	is.NoErr(err)
	be.CopyRemoteInfo(ctx, "mirror", remote, true, true)
	r, err = be.Repository(ctx, "mirror")
	is.NoErr(err)
	is.Equal(r.Description(), "First")

	gr, err := r.Open()
	is.NoErr(err)
	cfg, err := gr.Config()
	is.NoErr(err)
	cfg.Section("remote").Subsection("origin").SetOption("url", remote)
	is.NoErr(gr.SetConfig(cfg))

	// The upstream changes; a sync follows it.
	routes["/v1/repos/up"] = `{"name":"up","project_name":"Up","description":"Second","access":"read-only"}`
	be.followRemoteInfo(ctx, r, gr)
	r, err = be.Repository(ctx, "mirror")
	is.NoErr(err)
	is.Equal(r.Description(), "Second")

	// A host with nothing to say leaves it alone.
	delete(routes, "/v1/repos/up")
	be.followRemoteInfo(ctx, r, gr)
	r, err = be.Repository(ctx, "mirror")
	is.NoErr(err)
	is.Equal(r.Description(), "Second")
}
