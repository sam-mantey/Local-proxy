package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// BridgeStdio relays MCP messages between stdin/stdout and a running
// LightProxy's HTTP endpoint. This lets stdio-only clients (e.g. Claude
// Desktop) talk to the desktop app.
func BridgeStdio(ctx context.Context, endpoint, token string) error {
	client := &http.Client{}
	if token != "" {
		client.Transport = bearerTransport{token: token, base: http.DefaultTransport}
	}
	remote, err := (&mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}).Connect(ctx)
	if err != nil {
		return fmt.Errorf("connecting to %s (is LightProxy running with MCP enabled?): %w", endpoint, err)
	}
	local, err := (&mcp.StdioTransport{}).Connect(ctx)
	if err != nil {
		remote.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 2)
	pump := func(from, to mcp.Connection) {
		for {
			msg, err := from.Read(ctx)
			if err != nil {
				errc <- err
				return
			}
			if err := to.Write(ctx, msg); err != nil {
				errc <- err
				return
			}
		}
	}
	go pump(local, remote)
	go pump(remote, local)
	err = <-errc
	cancel()
	local.Close()
	remote.Close()
	if errors.Is(err, io.EOF) {
		return nil // client closed stdin: normal shutdown
	}
	return err
}
