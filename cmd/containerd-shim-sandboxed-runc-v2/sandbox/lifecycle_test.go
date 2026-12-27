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
	"testing"

	"github.com/stretchr/testify/require"

	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
)

type lifecycleStub struct {
	prepareErr error
	released   []string
}

func (l *lifecycleStub) PrepareSandbox(context.Context, *api.CreateSandboxRequest) (map[string]string, error) {
	return map[string]string{"example": "ready"}, l.prepareErr
}

func (l *lifecycleStub) ReleaseSandbox(ctx context.Context, id string) error {
	l.released = append(l.released, id)
	return ctx.Err()
}

func TestSandboxLifecycle(t *testing.T) {
	ctx := t.Context()
	inst := &instance{cfg: &Config{ID: "id"}}
	svc := &Service{}
	req := &api.CreateSandboxRequest{SandboxID: "id"}
	require.NoError(t, svc.prepareExtensions(ctx, inst, req))
	require.Nil(t, inst.releaseExtension)
	hook := &lifecycleStub{prepareErr: errors.New("offline")}
	svc.lifecycle = hook
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.EqualError(t, svc.prepareExtensions(canceled, inst, req), "offline")
	require.Equal(t, []string{"id"}, hook.released)
	require.Nil(t, inst.releaseExtension)
	hook.prepareErr = nil
	require.NoError(t, svc.prepareExtensions(ctx, inst, req))
	require.Equal(t, "ready", inst.extensionInfo["example"])
	require.NoError(t, inst.releaseExtension(ctx))
	require.Equal(t, []string{"id", "id"}, hook.released)
}

func TestRetryExtensionRelease(t *testing.T) {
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
