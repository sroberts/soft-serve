package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/soft-serve/pkg/git"
	"github.com/charmbracelet/soft-serve/pkg/lfs"
	"github.com/charmbracelet/soft-serve/pkg/proto"
	"github.com/matryer/is"
)

// syncBuffer is a bytes.Buffer safe to write from more than one goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A credential must never reach the log, on any way in: an access token as
// the basic-auth username or password, after the Token or Bearer scheme, or
// the JWT that git-lfs-authenticate hands out. Each is tried valid and
// invalid, with logging at debug so nothing is filtered out.
func TestAuthNeverLogsCredentials(t *testing.T) {
	is := is.New(t)
	logs := &syncBuffer{}
	logger := log.NewWithOptions(logs, log.Options{Level: log.DebugLevel})
	prev := log.Default()
	log.SetDefault(logger) // the backend takes its logger when it's made
	t.Cleanup(func() { log.SetDefault(prev) })

	ctx, be, _ := newLFSTestContext(t)
	ctx = log.WithContext(ctx, logger)
	owner, err := be.CreateUser(ctx, "owner", proto.UserOptions{})
	is.NoErr(err)
	repo, err := be.CreateRepository(ctx, "secret", owner, proto.RepositoryOptions{Private: true})
	is.NoErr(err)
	good, err := be.CreateAccessToken(ctx, owner, "t", time.Now().Add(time.Hour), true)
	is.NoErr(err)
	const bad = "ss_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// git-lfs-authenticate, over SSH: its JWT goes to the client only.
	var out bytes.Buffer
	lctx := proto.WithRepositoryContext(proto.WithUserContext(ctx, owner), repo)
	is.NoErr(git.LFSAuthenticate(lctx, git.ServiceCommand{Stdout: &out, Args: []string{"secret", lfs.OperationDownload}}))
	var res lfs.AuthenticateResponse
	is.NoErr(json.Unmarshal(out.Bytes(), &res))
	lfsJWT := strings.TrimPrefix(res.Header["Authorization"], "Bearer ")
	is.True(lfsJWT != "" && lfsJWT != res.Header["Authorization"])

	basic := func(user, pass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	secrets := []string{good, bad, lfsJWT, "not-a-password"}
	headers := []string{
		basic(good, ""), basic(bad, ""), // the token as the username
		basic("owner", good), basic("owner", bad), // the token as the password
		basic(good, "x"), basic(bad, "x"), // as the username, with a password
		basic("owner", "not-a-password"),
		"Token " + good, "Token " + bad,
		"Bearer " + lfsJWT, "Bearer " + lfsJWT + "x", "Bearer " + good,
	}
	for _, h := range headers {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/secret.git/info/lfs/objects/batch", nil)
		r.Header.Set("Authorization", h)
		_, _ = parseAuthHdr(r, "secret") // only what it logs matters here
	}

	got := logs.String()
	if !strings.Contains(got, "generated token") || !strings.Contains(got, "invalid password or token") {
		t.Fatalf("the paths under test logged nothing; the test is not looking:\n%s", got)
	}
	for _, s := range secrets {
		if strings.Contains(got, s) {
			t.Errorf("the log contains a credential %.12s...:\n%s", s, got)
		}
	}
}
