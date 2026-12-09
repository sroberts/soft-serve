// Package audit describes where a change to the server came from, so the
// backend can record who made it and through which interface.
//
// The handlers for each interface put an Origin in the request's context
// as soon as they know the caller: the web pages, the REST API and MCP in
// pkg/web, the SSH commands and TUI in pkg/ssh, and git over HTTP in the
// git routes. Git hooks run in a process of their own, so the server hands
// the origin to them in the environment instead (see Environ and
// FromEnviron). The backend reads it back when it records a change.
package audit

import (
	"context"
	"os"
)

// The interfaces a change can come through.
const (
	// Web is the web pages.
	Web = "web"
	// REST is the REST API under /v1.
	REST = "rest"
	// MCP is the MCP endpoint at /mcp.
	MCP = "mcp"
	// SSH is the SSH commands, the SSH TUI and git over SSH.
	SSH = "ssh"
	// HTTP is git over HTTP(S): pushes, and LFS uploads and locks.
	HTTP = "http"
	// Unknown is a change whose interface nobody recorded. Every surface
	// sets one, so seeing it in the log means a path was missed.
	Unknown = "unknown"
)

// Origin is where a change came from.
type Origin struct {
	// Interface is one of Web, REST, MCP, SSH or HTTP.
	Interface string
	// Gateway is the verified Outpost username when the request came
	// through Outpost's login gateway, whether or not it matched a Soft
	// Serve user; empty otherwise.
	Gateway string
}

// OriginContextKey is the context key for the Origin. It is exported for
// contexts, like an SSH session's, that are set by key.
var OriginContextKey = &struct{ string }{"audit-origin"}

// WithOrigin returns ctx carrying o.
func WithOrigin(ctx context.Context, o Origin) context.Context {
	return context.WithValue(ctx, OriginContextKey, o)
}

// WithInterface returns ctx carrying an origin with interface iface and no
// gateway identity.
func WithInterface(ctx context.Context, iface string) context.Context {
	return WithOrigin(ctx, Origin{Interface: iface})
}

// FromContext returns the origin in ctx. An interface nobody set is Unknown.
func FromContext(ctx context.Context) Origin {
	o, _ := ctx.Value(OriginContextKey).(Origin)
	if o.Interface == "" {
		o.Interface = Unknown
	}
	return o
}

// The environment variables that carry an origin to git hooks. The server
// sets them on the git process it starts; nothing from the client reaches
// that environment.
const (
	EnvInterface = "SOFT_SERVE_AUDIT_INTERFACE"
	EnvGateway   = "SOFT_SERVE_AUDIT_GATEWAY"
)

// Environ returns the environment that hands o to a git hook. Both
// variables are always set, so they override any the server itself was
// started with.
func Environ(o Origin) []string {
	return []string{EnvInterface + "=" + o.Interface, EnvGateway + "=" + o.Gateway}
}

// FromEnviron returns the origin the server handed this hook process, or
// fallback's interface when it handed none.
func FromEnviron(fallback string) Origin {
	o := Origin{Interface: os.Getenv(EnvInterface), Gateway: os.Getenv(EnvGateway)}
	if o.Interface == "" {
		o.Interface = fallback
	}
	return o
}
