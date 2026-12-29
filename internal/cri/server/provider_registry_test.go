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

package server

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	provider "github.com/containerd/containerd/api/runtime/sandbox/provider/v1"
	criconfig "github.com/containerd/containerd/v2/internal/cri/config"
	sandboxstore "github.com/containerd/containerd/v2/internal/cri/store/sandbox"
)

func TestProviderRegistry(t *testing.T) {
	config := criconfig.Config{}
	config.Runtimes = map[string]criconfig.Runtime{"static": {SandboxProviderSocket: "/run/static.sock"}}
	require.Nil(t, newProviderRegistry(config))
	dir, err := os.MkdirTemp("/tmp", "reg-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })
	config.StateDir = filepath.Join(dir, "cri")
	config.Runtimes["isolated"] = criconfig.Runtime{SandboxProvider: "router"}
	r := newProviderRegistry(config)
	_, err = r.start()
	require.NoError(t, err)
	t.Cleanup(r.server.Stop)
	conn, err := grpc.NewClient("unix://"+filepath.Join(dir, "sandbox-registration", "registration.sock"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	client := provider.NewProviderRegistrationClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	register := func(ctx context.Context, name string) codes.Code {
		stream, err := client.Register(ctx, &provider.RegisterRequest{Name: name, PrimaryNetwork: name == "dynamic" || name == "../dynamic"})
		require.NoError(t, err)
		_, err = stream.Recv()
		return status.Code(err)
	}
	require.Equal(t, codes.PermissionDenied, register(ctx, "other"))
	require.Equal(t, codes.FailedPrecondition, register(ctx, "router"))
	path := filepath.Join(dir, "sandbox-providers", "router.sock")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	server := grpc.NewServer()
	h := health.NewServer()
	healthpb.RegisterHealthServer(server, h)
	go func() { _ = server.Serve(l) }()
	t.Cleanup(server.Stop)
	service := provider.SandboxProvider_ServiceDesc.ServiceName
	h.SetServingStatus(service, healthpb.HealthCheckResponse_NOT_SERVING)
	session, disconnect := context.WithCancel(ctx)
	defer disconnect()
	require.Equal(t, codes.OK, register(session, "router"))
	require.Equal(t, codes.AlreadyExists, register(ctx, "router"))
	_, err = r.resolve(ctx, "router")
	require.Equal(t, codes.Unavailable, status.Code(err))
	h.SetServingStatus(service, healthpb.HealthCheckResponse_SERVING)
	socket, err := r.resolve(ctx, "router")
	require.NoError(t, err)
	require.Equal(t, path, socket)
	_, err = r.lookup(ctx, "router", true)
	require.Error(t, err)
	require.Equal(t, codes.PermissionDenied, register(ctx, "../dynamic"))
	require.NoError(t, os.Link(path, filepath.Join(dir, "sandbox-providers", "dynamic.sock")))
	require.Equal(t, codes.OK, register(ctx, "dynamic"))
	_, err = r.lookup(ctx, "dynamic", true)
	require.NoError(t, err)
	if goruntime.GOOS == "linux" && os.Geteuid() == 0 {
		r.policyDir = dir
		config.DefaultRuntimeName = "demo"
		config.Runtimes["demo"] = criconfig.Runtime{Sandboxer: string(criconfig.ModeShim)}
		svc := &criService{config: config, providers: r}
		policy := filepath.Join(dir, "demo")
		for _, tt := range []struct {
			name  string
			ready bool
		}{{"missing", false}, {"router", false}, {"../dynamic", false}, {"dynamic", true}} {
			require.NoError(t, os.WriteFile(policy, []byte(tt.name), 0600))
			require.Equal(t, tt.ready, svc.networkCondition(ctx).Status)
		}
		require.NoError(t, os.Chmod(policy, 0666))
		_, err = r.primary(ctx, "demo")
		require.Error(t, err)
	}
	disconnect()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.slots["router"] == nil
	}, 2*time.Second, 10*time.Millisecond)
	_, err = r.resolve(ctx, "router")
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Equal(t, codes.OK, register(ctx, "router"))
}

func TestPrimaryProviderMetadata(t *testing.T) {
	s := sandboxstore.Sandbox{}
	s.PrimaryProvider = "/run/provider.sock"
	for _, ip := range []string{"", "bad", "127.0.0.1", "::", "192.0.2.2"} {
		require.Error(t, recordPrimaryIPs(&s, ip, []string{"192.0.2.2"}))
	}
	require.NoError(t, recordPrimaryIPs(&s, "192.0.2.2", []string{"2001:db8::1"}))
	data, err := json.Marshal(&s.Metadata)
	require.NoError(t, err)
	restored := sandboxstore.Sandbox{}
	require.NoError(t, json.Unmarshal(data, &restored.Metadata))
	require.Equal(t, s.Metadata, restored.Metadata)
	require.NoError(t, (&criService{}).teardownPodNetwork(t.Context(), restored))
}
