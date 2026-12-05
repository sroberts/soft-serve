package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"charm.land/log/v2"
	"github.com/charmbracelet/soft-serve/pkg/backend"
	"github.com/charmbracelet/soft-serve/pkg/config"
	"github.com/charmbracelet/soft-serve/pkg/proto"
)

// caller is who a web, REST or MCP request is from.
type caller struct {
	// user is the Soft Serve user whose access applies; nil means anonymous.
	user proto.User
	// outpostUser is the verified Outpost username, when the gateway fronts
	// us and the request carried a valid identity token, and outpostEmail
	// the email it gives for them, if any.
	outpostUser  string
	outpostEmail string
}

var errBadCredentials = errors.New("invalid credentials")

// identifyCaller works out who is calling:
//
//  1. Soft Serve credentials in Authorization (an access token as
//     "Token <token>", or basic auth), when the caller sends them. These pass
//     through Outpost's gateway untouched, and a bad one is refused rather
//     than ignored.
//  2. Behind Outpost's gateway, the verified X-Outpost-Identity token, as the
//     Soft Serve user of the same name. An Outpost user with no Soft Serve
//     account of that name sees what anonymous callers see.
//  3. Otherwise anonymous, with the server's anon-access level.
//
// Soft Serve presents no login of its own on these pages.
func identifyCaller(r *http.Request, v *outpostVerifier) (caller, error) {
	ctx := r.Context()
	if hasSoftServeCredentials(r) {
		user, err := parseAuthHdr(r, "")
		if err != nil || user == nil {
			return caller{}, errBadCredentials
		}
		return caller{user: user}, nil
	}
	id, ok := gatewayIdentity(r, v)
	if !ok {
		return caller{}, nil
	}
	return caller{user: softServeUser(ctx, id.name), outpostUser: id.name, outpostEmail: id.email}, nil
}

// gatewayIdentity is the caller's verified Outpost identity, when the gateway
// fronts us (v isn't nil) and the request carries one. A token that fails to
// verify is logged and treated as none: the gateway removes any
// X-Outpost-Identity it didn't set, so a bad one is from a neighbour on this
// machine, not a client with the wrong credentials.
func gatewayIdentity(r *http.Request, v *outpostVerifier) (outpostIdentity, bool) {
	if v == nil {
		return outpostIdentity{}, false
	}
	id, err := v.verifyIdentity(r)
	if err != nil {
		if !errors.Is(err, errNoIdentity) {
			log.FromContext(r.Context()).Warn("ignoring outpost identity", "err", err)
		}
		return outpostIdentity{}, false
	}
	return id, true
}

// hasSoftServeCredentials reports whether the request carries credentials
// in Authorization that are ours to check. Outpost access tokens are not:
// the gateway removes them, and they never name a Soft Serve user.
func hasSoftServeCredentials(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	return h != "" && !isOutpostToken(h)
}

// isOutpostToken reports whether an Authorization header holds an Outpost
// access token. The gateway removes these before they reach us, so seeing one
// means the request didn't come through it; it is not ours to check.
func isOutpostToken(h string) bool {
	scheme, tok, _ := strings.Cut(h, " ")
	return strings.EqualFold(scheme, "bearer") && strings.HasPrefix(strings.TrimSpace(tok), "opat_")
}

func softServeUser(ctx context.Context, name string) proto.User {
	u, err := backend.FromContext(ctx).User(ctx, name)
	if err != nil {
		return nil
	}
	return u
}

// newCallerBrowser is the browser for a web, REST or MCP request: HTTPS clone
// URLs at the address the caller reached us at, and behind the gateway, the
// Outpost app name an access token for git has to reach.
func newCallerBrowser(r *http.Request, c caller, v *outpostVerifier) *browser {
	ctx := r.Context()
	b := newBrowser(ctx, c.user, baseURL(r), sshURL(config.FromContext(ctx), r))
	b.owner = ownerFor(ctx, c.outpostEmail)
	if v != nil {
		b.outpostApp = v.service
	}
	return b
}

// baseURL is the scheme and host the caller reached us at. Behind Outpost
// the node terminates TLS and says so in X-Forwarded-Proto, and Host is
// preserved, so nothing about our address is configured.
func baseURL(r *http.Request) string {
	host := requestHost(r)
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		scheme = p
	}
	return scheme + "://" + host
}

// requestHost is the host (and port, if any) the caller reached us at, or ""
// when the request doesn't say or says something that isn't a host.
func requestHost(r *http.Request) string {
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	if strings.ContainsAny(host, "/\\ @") {
		return ""
	}
	return host
}

// sshURL is the ssh:// address to show this caller for cloning and for the
// ssh command, or "" when there's none that would work for them.
//
// A configured public URL is used as is, unless it points at this machine
// (the default, ssh://localhost:23231) and the caller is somewhere else: then
// it's wrong for them. If SSH listens on every interface, the caller can
// reach it at the host they reached these pages at, on the SSH port. If it
// listens only on loopback (as under Outpost), it's reachable only through a
// forward we can't see, so nothing is shown.
func sshURL(cfg *config.Config, r *http.Request) string {
	if cfg == nil || !cfg.SSH.Enabled || cfg.SSH.PublicURL == "" {
		return ""
	}
	u, err := url.Parse(cfg.SSH.PublicURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	if !isLoopback(u.Hostname()) {
		return cfg.SSH.PublicURL
	}
	viewHost := requestHost(r)
	if h, _, err := net.SplitHostPort(viewHost); err == nil {
		viewHost = h
	}
	viewHost = strings.Trim(viewHost, "[]")
	if viewHost == "" || isLoopback(viewHost) {
		return cfg.SSH.PublicURL
	}
	listenHost, port, err := net.SplitHostPort(cfg.SSH.ListenAddr)
	if err != nil || isLoopback(listenHost) {
		return ""
	}
	if port == "22" {
		if strings.Contains(viewHost, ":") {
			return "ssh://[" + viewHost + "]"
		}
		return "ssh://" + viewHost
	}
	return "ssh://" + net.JoinHostPort(viewHost, port)
}

// isLoopback says whether host names this machine only.
func isLoopback(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
