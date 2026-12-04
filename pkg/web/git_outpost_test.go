package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/matryer/is"
)

// gitAt runs git in dir, sending the extra header to the server when it isn't
// empty, as git does once http.extraHeader is set. It returns git's output
// and whether it succeeded.
func gitAt(t *testing.T, dir, header string, args ...string) (string, bool) {
	t.Helper()
	full := []string{"-c", "credential.helper=", "-c", "core.askPass=true"}
	if header != "" {
		full = append(full, "-c", "http.extraHeader="+header)
	}
	cmd := exec.CommandContext(t.Context(), "git", append(full, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@example.com",
		"GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// Behind Outpost's gateway, git reaches us with an Outpost access token the
// gateway exchanges for X-Outpost-Identity. The identity is the Soft Serve
// user of the same name, with the same access checks as SSH.
func TestGitThroughGateway(t *testing.T) {
	f := newViewFixture(t)
	srv := httptest.NewServer(f.handler)
	t.Cleanup(srv.Close)
	as := func(user string) string {
		return outpostIdentityHeader + ": " + f.outpost.token(t, user, viewHost, nil)
	}
	clone := func(t *testing.T, header, repo string) (string, bool) {
		t.Helper()
		return gitAt(t, t.TempDir(), header, "clone", "-q", srv.URL+"/"+repo+".git", "out")
	}

	t.Run("an identity reads what its user may read", func(t *testing.T) {
		out, ok := clone(t, as("owner"), "secret")
		if !ok {
			t.Fatalf("owner clone of secret failed:\n%s", out)
		}
	})

	t.Run("no identity is anonymous", func(t *testing.T) {
		if out, ok := clone(t, "", "secret"); ok {
			t.Fatalf("anonymous clone of secret worked:\n%s", out)
		}
		if out, ok := clone(t, "", "group/open"); !ok {
			t.Fatalf("anonymous clone of a public repo failed:\n%s", out)
		}
	})

	t.Run("another user's identity is theirs", func(t *testing.T) {
		if out, ok := clone(t, as("stranger"), "secret"); ok {
			t.Fatalf("stranger cloned secret:\n%s", out)
		}
	})

	t.Run("an Outpost user with no account is anonymous", func(t *testing.T) {
		if out, ok := clone(t, as("ghost"), "secret"); ok {
			t.Fatalf("ghost cloned secret:\n%s", out)
		}
		if out, ok := clone(t, as("ghost"), "group/open"); !ok {
			t.Fatalf("ghost couldn't clone a public repo:\n%s", out)
		}
	})

	t.Run("a token that doesn't verify is ignored", func(t *testing.T) {
		forged := f.outpost.token(t, "owner", viewHost, func(c *jwt.MapClaims) { (*c)["svc"] = "something-else" })
		if out, ok := clone(t, outpostIdentityHeader+": "+forged, "secret"); ok {
			t.Fatalf("forged identity cloned secret:\n%s", out)
		}
		if out, ok := clone(t, "X-Outpost-User: owner", "secret"); ok {
			t.Fatalf("X-Outpost-User alone cloned secret:\n%s", out)
		}
	})

	// Every push starts by asking for receive-pack's refs, which is where
	// access is checked. (A whole push would run the server's hooks, which
	// here would be this test binary.)
	t.Run("pushes need write access", func(t *testing.T) {
		is := is.New(t)
		path := "/group/open.git/info/refs?service=git-receive-pack"
		for _, c := range []struct {
			user string
			want int
		}{{"owner", http.StatusOK}, {"stranger", http.StatusForbidden}, {"ghost", http.StatusUnauthorized}, {"", http.StatusUnauthorized}} {
			r := req{path: path}
			if c.user != "" {
				r.identity = f.outpost.token(t, c.user, viewHost, nil)
			}
			is.Equal(f.do(r).Code, c.want) // push access for c.user
		}
	})
}

// Credentials in Authorization still come first behind the gateway: a bad
// one is refused rather than falling back on the identity.
func TestGitGatewayAuthorizationFirst(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)
	w := f.do(req{
		path:     "/secret.git/info/refs?service=git-upload-pack",
		auth:     "Token nope",
		identity: f.outpost.token(t, "owner", viewHost, nil),
	})
	is.Equal(w.Code, http.StatusUnauthorized)

	w = f.do(req{path: "/secret.git/info/refs?service=git-upload-pack", auth: "Token " + f.ownerToken})
	is.Equal(w.Code, http.StatusOK)

	// An Outpost access token in Authorization isn't ours to check, as on
	// the web pages, so the identity still applies.
	w = f.do(req{
		path:     "/secret.git/info/refs?service=git-upload-pack",
		auth:     "Bearer opat_whatever",
		identity: f.outpost.token(t, "owner", viewHost, nil),
	})
	is.Equal(w.Code, http.StatusOK)
}

// The setup command is pasted into a shell, so an address the shell would
// read differently, such as an IPv6 host's brackets, is quoted.
func TestCloneSetupQuoting(t *testing.T) {
	for base, want := range map[string]string{
		"https://git.example.com":      `git config --global http.https://git.example.com/.extraHeader "Outpost-Token: <your token>"`,
		"http://[::1]:23232":           `git config --global 'http.http://[::1]:23232/.extraHeader' "Outpost-Token: <your token>"`,
		"http://it's.example.com:8080": `git config --global 'http.http://it'\''s.example.com:8080/.extraHeader' "Outpost-Token: <your token>"`,
	} {
		b := &browser{base: base, outpostApp: "soft-serve"}
		if got := b.cloneURLs("r").HTTPSSetup; got != want {
			t.Errorf("setup for %s:\n got %s\nwant %s", base, got, want)
		}
	}
}

// The command the page offers to paste reads the token and saves it so git
// sends it to this server, in the shells people paste into.
func TestCloneSetupPromptWorks(t *testing.T) {
	b := &browser{base: "http://[::1]:23232", outpostApp: "soft-serve"}
	cmd := b.cloneURLs("r").HTTPSSetupPrompt
	for _, sh := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		t.Run(sh, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "gitconfig")
			run := exec.CommandContext(t.Context(), sh, "-c", cmd)
			run.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+cfg)
			run.Stdin = strings.NewReader("opat_example\n")
			if out, err := run.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", cmd, err, out)
			}
			get := exec.CommandContext(t.Context(), "git", "config", "--global", "--get-urlmatch", "http.extraHeader", "http://[::1]:23232/r.git")
			get.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+cfg)
			out, err := get.Output()
			if err != nil || strings.TrimSpace(string(out)) != "Outpost-Token: opat_example" {
				t.Fatalf("saved header = %q, %v", out, err)
			}
			undo := exec.CommandContext(t.Context(), sh, "-c", b.cloneURLs("r").HTTPSSetupUndo)
			undo.Env = get.Env
			if out, err := undo.CombinedOutput(); err != nil {
				t.Fatalf("undo: %v\n%s", err, out)
			}
			again := exec.CommandContext(t.Context(), "git", "config", "--global", "--get-urlmatch", "http.extraHeader", "http://[::1]:23232/r.git")
			again.Env = get.Env
			if out, err := again.Output(); err == nil {
				t.Fatalf("header still saved after undo: %q", out)
			}
		})
	}
}

// keepFlags keeps each option whole without changing the command's text, and
// escapes everything else.
func TestKeepFlags(t *testing.T) {
	for in, want := range map[string]string{
		`outpost token create <you> --app soft-serve`: `outpost token create &lt;you&gt; <span class="nobr">--app</span> soft-serve`,
		`git config --global 'http.x' "a: $T"`:        `git config <span class="nobr">--global</span> &#39;http.x&#39; &#34;a: $T&#34;`,
		`no-flags here`:                               `no-flags here`,
	} {
		if got := string(keepFlags(in)); got != want {
			t.Errorf("keepFlags(%q)\n got %s\nwant %s", in, got, want)
		}
	}
}

// The token command an admin pastes quotes the signed-in username, so a
// name with shell syntax in it can't make that command run something else.
func TestCloneSetupQuotesUsername(t *testing.T) {
	f := newViewFixture(t)
	w := f.do(req{path: "/group/open", identity: f.outpost.token(t, "o'x;id", viewHost, nil)})
	wantStatus(t, w, http.StatusOK, "repo page")
	if want := `outpost token create &#39;o&#39;\&#39;&#39;x;id&#39; <span class="nobr">--app</span> soft-serve`; !strings.Contains(w.Body.String(), want) {
		t.Errorf("page lacks %q", want)
	}
}

// A browser's session cookie makes a request someone's behind the gateway,
// so the git routes refuse what a browser says comes from another site.
func TestGitRefusesCrossSiteRequests(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)
	id := f.outpost.token(t, "owner", viewHost, nil)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site"},
		{"Origin": "https://evil.example"},
	} {
		w := f.do(req{method: http.MethodPost, path: "/group/open.git/git-receive-pack", identity: id, header: h})
		is.Equal(w.Code, http.StatusForbidden)
	}
	// Reads are safe methods and still answered.
	w := f.do(req{path: "/secret.git/info/refs?service=git-upload-pack", identity: id, header: map[string]string{"Sec-Fetch-Site": "cross-site"}})
	is.Equal(w.Code, http.StatusOK)
}

// Behind the gateway the clone panel offers HTTPS, with the command that
// makes git send an Outpost access token.
func TestCloneURLsBehindGateway(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)

	w := f.do(req{path: "/group/open", identity: f.outpost.token(t, "owner", viewHost, nil)})
	wantStatus(t, w, http.StatusOK, "repo page")
	body := w.Body.String()
	for _, want := range []string{
		`git clone http://` + viewHost + `/group/open.git`,
		`outpost token create owner <span class="nobr">--app</span> soft-serve`,
		`<span class="nobr">-rs</span> T &amp;&amp; git config <span class="nobr">--global</span> http.http://` + viewHost + `/.extraHeader &#34;Outpost-Token: $T&#34;; unset T; echo`,
		`git config <span class="nobr">--global</span> <span class="nobr">--unset</span> http.http://` + viewHost + `/.extraHeader`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	direct := &viewFixture{handler: newRouter(f.ctx, nil)}
	w = direct.do(req{path: "/group/open"})
	is.True(!strings.Contains(w.Body.String(), "Outpost-Token"))
}

// The receive-pack ref advertisement is a GET, which CrossOriginProtection
// lets through, yet it creates a missing repository for a caller who may
// push. Behind the gateway a browser's Lax session cookie rides along on a
// cross-site navigation and on any request from a sibling app's page, so a
// browser that says the request comes from elsewhere must not create one.
func TestGitCrossSiteGetCreatesNothing(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)
	id := f.outpost.token(t, "owner", viewHost, nil)
	exists := func(name string) bool {
		_, err := f.be.Repository(f.ctx, name)
		return err == nil
	}
	for i, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"},
		{"Origin": "https://evil.example"},
	} {
		name := "csrf" + string(rune('a'+i))
		w := f.do(req{path: "/" + name + ".git/info/refs?service=git-receive-pack", identity: id, header: h})
		is.True(w.Code != http.StatusOK) // cross-site GET answered
		is.True(!exists(name))           // cross-site GET created a repository
	}

	// git sends no fetch metadata, and a page of our own is same-origin;
	// a URL the user typed is "none". All of those still create.
	for i, h := range []map[string]string{
		nil,
		{"Sec-Fetch-Site": "same-origin"},
		{"Sec-Fetch-Site": "none"},
	} {
		name := "push" + string(rune('a'+i))
		w := f.do(req{path: "/" + name + ".git/info/refs?service=git-receive-pack", identity: id, header: h})
		wantStatus(t, w, http.StatusOK, "push-to-create")
		is.True(exists(name))
	}
}
