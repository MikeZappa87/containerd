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

package sandboxprovider_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	provider "github.com/containerd/containerd/api/runtime/sandbox/provider/v1"
	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/containerd/api/types"
	"github.com/containerd/containerd/v2/pkg/sandboxprovider"
)

type server struct {
	provider.UnimplementedSandboxProviderServer
}

func (server) PrepareSandbox(ctx context.Context, r *provider.PrepareSandboxRequest) (*provider.PrepareSandboxResponse, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, status.Error(codes.InvalidArgument, "unbounded request")
	}
	if r.SandboxID == "missing" {
		return &provider.PrepareSandboxResponse{}, nil
	}
	if r.SandboxID != "pod" || r.NetnsPath != "/run/netns/test" || r.Annotations["profile"] != "storage" {
		return nil, status.Error(codes.InvalidArgument, "wrong request")
	}
	return &provider.PrepareSandboxResponse{Network: &types.SandboxNetwork{PrimaryIp: "192.0.2.2"}}, nil
}

func (server) ReleaseSandbox(_ context.Context, r *provider.ReleaseSandboxRequest) (*provider.ReleaseSandboxResponse, error) {
	if r.SandboxID != "pod" {
		return nil, status.Error(codes.NotFound, "unknown sandbox")
	}
	return &provider.ReleaseSandboxResponse{}, nil
}

func TestClient(t *testing.T) {
	// Keep the Unix socket path below the platform limit even with a long TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "provider-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })
	path := filepath.Join(dir, "provider.sock")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	srv := grpc.NewServer()
	provider.RegisterSandboxProviderServer(srv, server{})
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	c := sandboxprovider.New(path)
	ctx := t.Context()
	req := &api.CreateSandboxRequest{SandboxID: "pod", Annotations: map[string]string{"profile": "storage"}, Sandbox: &types.Sandbox{Config: &types.SandboxConfig{NetnsPath: "/run/netns/test"}}}
	network, err := c.PrepareSandbox(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "192.0.2.2", network.PrimaryIp)
	require.NoError(t, sandboxprovider.New(path).ReleaseSandbox(ctx, "pod"))
	require.Equal(t, codes.NotFound, status.Code(c.ReleaseSandbox(ctx, "unknown")))
	req.SandboxID = "missing"
	_, err = c.PrepareSandbox(ctx, req)
	require.ErrorContains(t, err, "omitted network result")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.Equal(t, codes.Canceled, status.Code(c.ReleaseSandbox(canceled, "pod")))
	require.Error(t, c.ReleaseSandbox(ctx, ""))
	require.Error(t, sandboxprovider.New("relative").ReleaseSandbox(ctx, "pod"))
	_, err = c.PrepareSandbox(ctx, nil)
	require.Error(t, err)
}
