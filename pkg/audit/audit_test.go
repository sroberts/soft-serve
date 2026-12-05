package audit

import (
	"context"
	"strings"
	"testing"
)

func TestOriginContext(t *testing.T) {
	if got := FromContext(context.Background()); got.Interface != Unknown || got.Gateway != "" {
		t.Errorf("empty context: %+v", got)
	}
	ctx := WithOrigin(context.Background(), Origin{Interface: MCP, Gateway: "ana"})
	if got := FromContext(ctx); got.Interface != MCP || got.Gateway != "ana" {
		t.Errorf("got %+v", got)
	}
	if got := FromContext(WithInterface(ctx, SSH)); got.Interface != SSH || got.Gateway != "" {
		t.Errorf("WithInterface keeps the gateway: %+v", got)
	}
}

// The server always sets both variables, so whatever the server process
// itself was started with can't stand in for them.
func TestOriginEnviron(t *testing.T) {
	t.Setenv(EnvInterface, "web")
	t.Setenv(EnvGateway, "mallory")
	env := Environ(Origin{Interface: HTTP})
	if len(env) != 2 || env[0] != EnvInterface+"=http" || env[1] != EnvGateway+"=" {
		t.Fatalf("Environ = %q", env)
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	if got := FromEnviron(SSH); got.Interface != HTTP || got.Gateway != "" {
		t.Errorf("FromEnviron = %+v", got)
	}
	t.Setenv(EnvInterface, "")
	if got := FromEnviron(SSH); got.Interface != SSH {
		t.Errorf("fallback: %+v", got)
	}
}
