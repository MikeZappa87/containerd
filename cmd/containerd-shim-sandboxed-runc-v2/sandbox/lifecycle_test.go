//go:build linux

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

package sandbox

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	provider "github.com/containerd/containerd/api/runtime/sandbox/provider/v1"
	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/containerd/api/types"
)

func serveProvider(t *testing.T, path string, server *recoveryServer) *grpc.Server {
	t.Helper()
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	srv := grpc.NewServer()
	provider.RegisterSandboxProviderServer(srv, server)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return srv
}

func testProviderService(t *testing.T, server *recoveryServer) *Service {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "rpc")
	serveProvider(t, path, server)
	network, err := prepareProvider(t.Context(), dir, path, &api.CreateSandboxRequest{SandboxID: "id"})
	require.NoError(t, err)
	return &Service{sandbox: &instance{cfg: &Config{ID: "id"}, bundle: dir, attachments: &types.SandboxAttachments{Network: network}, done: make(chan struct{})}}
}

func TestSandboxLifecycle(t *testing.T) {
	ctx := t.Context()
	server := &recoveryServer{releases: make(chan string, 3)}
	dir := t.TempDir()
	path := filepath.Join(dir, "rpc")
	serveProvider(t, path, server)
	req := &api.CreateSandboxRequest{SandboxID: "id"}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := prepareProvider(canceled, dir, path, req)
	require.Error(t, err)
	require.Len(t, server.releases, 1)
	_, err = prepareProvider(ctx, dir, path, req)
	require.ErrorContains(t, err, "omitted network result")
	require.Len(t, server.releases, 2)
	require.NoFileExists(t, filepath.Join(dir, providerFile))
}

func TestRetryExtensionRelease(t *testing.T) {
	server := &recoveryServer{network: &types.SandboxNetwork{PrimaryIp: "192.0.2.2", AdditionalIps: []string{"2001:db8::2"}}, releases: make(chan string, 3)}
	server.onRelease = func() error {
		if len(server.releases) == 1 {
			return errors.New("offline")
		}
		return nil
	}
	s := testProviderService(t, server)
	ctx := t.Context()
	resp, err := s.StartSandbox(ctx, &api.StartSandboxRequest{SandboxID: "id"})
	require.NoError(t, err)
	require.Equal(t, server.network.PrimaryIp, resp.Attachments.Network.PrimaryIp)
	require.Equal(t, server.network.AdditionalIps, resp.Attachments.Network.AdditionalIps)
	r := &api.StopSandboxRequest{SandboxID: "id"}
	_, err = s.StopSandbox(ctx, r)
	require.ErrorContains(t, err, "offline")
	require.True(t, s.sandbox.stopped)
	for range 2 {
		_, err = s.StopSandbox(ctx, r)
		require.NoError(t, err)
	}
	require.Len(t, server.releases, 2)
}

func TestBlockedReleaseAllowsObservation(t *testing.T) {
	entered, unblock := make(chan struct{}), make(chan struct{})
	defer close(unblock)
	svc := testProviderService(t, &recoveryServer{network: &types.SandboxNetwork{}, releases: make(chan string, 1), onRelease: func() error {
		close(entered)
		<-unblock
		return errors.New("offline")
	}})
	svc.sandbox.started = true
	ctx := t.Context()
	go func() { _, _ = svc.StopSandbox(ctx, &api.StopSandboxRequest{SandboxID: "id"}) }()
	observed := make(chan struct{})
	go func() {
		<-entered
		defer close(observed)
		status, err := svc.SandboxStatus(ctx, &api.SandboxStatusRequest{SandboxID: "id"})
		if err != nil || status.GetState() != stateNotReady {
			t.Errorf("status: %v %v", status, err)
		}
		if _, err := svc.PingSandbox(ctx, &api.PingRequest{SandboxID: "id"}); err != nil {
			t.Error(err)
		}
		if _, err := svc.WaitSandbox(ctx, &api.WaitSandboxRequest{SandboxID: "id"}); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-observed:
	case <-time.After(3 * time.Second):
		t.Fatal("release blocked observation")
	}
}

type recoveryServer struct {
	provider.UnimplementedSandboxProviderServer
	network   *types.SandboxNetwork
	onRelease func() error
	releases  chan string
}

func (s *recoveryServer) PrepareSandbox(context.Context, *provider.PrepareSandboxRequest) (*provider.PrepareSandboxResponse, error) {
	return &provider.PrepareSandboxResponse{Network: s.network}, nil
}
func (s *recoveryServer) ReleaseSandbox(_ context.Context, r *provider.ReleaseSandboxRequest) (*provider.ReleaseSandboxResponse, error) {
	s.releases <- r.GetSandboxID()
	if s.onRelease != nil {
		if err := s.onRelease(); err != nil {
			return nil, err
		}
	}
	return &provider.ReleaseSandboxResponse{}, nil
}

func TestProviderReleaseAfterShimLoss(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rpc")
	server := &recoveryServer{network: &types.SandboxNetwork{}, releases: make(chan string, 2)}
	start := func() *grpc.Server { return serveProvider(t, path, server) }
	srv := start()
	ctx := t.Context()
	_, err := prepareProvider(ctx, dir, path, &api.CreateSandboxRequest{SandboxID: "id"})
	require.NoError(t, err)
	srv.Stop()
	// The delete path has no access to the original service instance.
	require.Error(t, ReleaseProvider(ctx, dir, "id"))
	_, err = os.Stat(filepath.Join(dir, providerFile))
	require.NoError(t, err)
	start()
	require.NoError(t, ReleaseProvider(ctx, dir, "id"))
	require.NoError(t, ReleaseProvider(ctx, dir, "id"))
	require.Len(t, server.releases, 1)
	require.Equal(t, "id", <-server.releases)
	require.NoFileExists(t, filepath.Join(dir, providerFile))
}
