//go:build linux && sandboxnet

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
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"

	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/containerd/api/types"
)

func TestRequiredNetworkIntent(t *testing.T) {
	inst := &instance{cfg: &Config{ID: "id", NetNSPath: "/run/netns/test"}}
	for _, ext := range []map[string]*anypb.Any{
		nil, {"metadata": nil}, {"metadata": {TypeUrl: "unknown"}}, {"metadata": {}, planKey: {}},
	} {
		r := &api.CreateSandboxRequest{Sandbox: &types.Sandbox{Extensions: ext}}
		require.Error(t, prepareExtensions(t.Context(), inst, r))
		require.Nil(t, inst.releaseExtension)
	}
	inst.cfg.HostNetwork = true
	r := &api.CreateSandboxRequest{Sandbox: &types.Sandbox{Extensions: map[string]*anypb.Any{planKey: {}}}}
	require.Error(t, prepareExtensions(t.Context(), inst, r))
}

func TestRetryNetworkRelease(t *testing.T) {
	attempts := 0
	inst := &instance{cfg: &Config{ID: "id"}, released: true, done: make(chan struct{}), releaseExtension: func(context.Context) error {
		attempts++
		if attempts == 1 {
			return errors.New("offline")
		}
		return nil
	}}
	s := &Service{sandbox: inst}
	r := &api.StopSandboxRequest{SandboxID: "id"}
	_, err := s.StopSandbox(t.Context(), r)
	require.ErrorContains(t, err, "offline")
	require.False(t, inst.stopped)
	for range 2 {
		_, err = s.StopSandbox(t.Context(), r)
		require.NoError(t, err)
	}
	require.Equal(t, 2, attempts)
}
