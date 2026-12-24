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

package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtime "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/containerd/containerd/v2/internal/cri/server/networkpoc"
	sandboxstore "github.com/containerd/containerd/v2/internal/cri/store/sandbox"
	"github.com/containerd/containerd/v2/pkg/netns"
)

func TestGRPCPodNetworkIntegration(t *testing.T) {
	binary := os.Getenv("CONTAINERD_NETWORK_POC_BINARY")
	if binary == "" {
		t.Skip("requires the POC binary and an isolated privileged Linux environment")
	}
	target, err := netns.NewNetNS(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, target.Remove()) })

	socket := filepath.Join(t.TempDir(), "network.sock")
	cmd := exec.Command(binary, "-socket", socket)
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	stopped := false
	stop := func() {
		if !stopped {
			require.NoError(t, cmd.Process.Kill())
			require.Error(t, cmd.Wait())
			stopped = true
		}
	}
	t.Cleanup(stop)

	client, err := networkpoc.NewClient(socket)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		return client.Status(ctx) == nil
	}, 5*time.Second, 50*time.Millisecond)
	socketInfo, err := os.Stat(socket)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), socketInfo.Mode().Perm())
	c := newStatusTestCRIService()
	c.grpcNetwork = client
	sandbox := sandboxstore.Sandbox{Metadata: sandboxstore.Metadata{
		ID:             strings.Repeat("b", 64),
		Config:         &runtime.PodSandboxConfig{},
		NetNSPath:      target.GetPath(),
		NetworkBackend: "grpc-v2-poc",
	}}

	require.NoError(t, c.setupPodNetwork(context.Background(), &sandbox))
	require.NotEmpty(t, sandbox.IP)
	require.NotNil(t, sandbox.CNIResult)
	require.NotNil(t, sandbox.GRPCNetworkResult)
	require.NoError(t, c.teardownPodNetwork(context.Background(), sandbox))

	stop()
	response, err := c.Status(context.Background(), &runtime.StatusRequest{})
	require.NoError(t, err)
	require.False(t, response.Status.Conditions[1].Status)
	require.Error(t, c.teardownPodNetwork(context.Background(), sandbox))

	sandbox.Config.PodNetwork = runtime.PodNetwork_POD_NETWORK_ISOLATED
	require.NoError(t, c.setupPodNetwork(context.Background(), &sandbox))
	require.NoError(t, c.teardownPodNetwork(context.Background(), sandbox))
}
