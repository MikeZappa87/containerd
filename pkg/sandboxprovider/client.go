//go:build !no_grpc

/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

// Package sandboxprovider calls a local sandbox provider from a runtime.
// The runtime owns lifecycle ordering, durable cleanup intent and retries.
package sandboxprovider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	provider "github.com/containerd/containerd/api/runtime/sandbox/provider/v1"
	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/containerd/api/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const callTimeout = 10 * time.Second

// Client contacts a provider over a Unix socket. Each call opens and closes
// its own connection so a runtime can release resources after a restart.
type Client struct{ socket string }

// New selects an operator-controlled absolute Unix socket path.
func New(socket string) *Client { return &Client{socket: socket} }

func (c *Client) connect() (*grpc.ClientConn, error) {
	if !filepath.IsAbs(c.socket) {
		return nil, errors.New("provider socket must be absolute")
	}
	target := url.URL{Scheme: "unix", Path: c.socket}
	return grpc.NewClient(target.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
}

// PrepareSandbox sends only the sandbox ID, network namespace path and
// annotations. A successful provider must return a network result, even
// when it has no addresses. The runtime must release after partial failure.
func (c *Client) PrepareSandbox(ctx context.Context, r *api.CreateSandboxRequest) (*types.SandboxNetwork, error) {
	if r.GetSandboxID() == "" {
		return nil, errors.New("missing sandbox ID")
	}
	conn, err := c.connect()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := provider.NewSandboxProviderClient(conn).PrepareSandbox(ctx, &provider.PrepareSandboxRequest{
		SandboxID:   r.GetSandboxID(),
		NetnsPath:   r.GetSandbox().GetConfig().GetNetnsPath(),
		Annotations: r.GetAnnotations(),
	})
	if err != nil {
		return nil, fmt.Errorf("sandbox provider prepare: %w", err)
	}
	if resp.GetNetwork() == nil {
		return nil, errors.New("sandbox provider omitted network result")
	}
	return resp.Network, nil
}

// ReleaseSandbox asks the provider to clean up a sandbox by ID.
// It can be retried without the original creation request.
func (c *Client) ReleaseSandbox(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("missing sandbox ID")
	}
	conn, err := c.connect()
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if _, err := provider.NewSandboxProviderClient(conn).ReleaseSandbox(ctx, &provider.ReleaseSandboxRequest{SandboxID: id}); err != nil {
		return fmt.Errorf("sandbox provider release: %w", err)
	}
	return nil
}
