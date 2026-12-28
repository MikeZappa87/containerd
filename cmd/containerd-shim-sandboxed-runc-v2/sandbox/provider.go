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
	"os"
	"path/filepath"

	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/containerd/api/types"
	"github.com/containerd/containerd/v2/pkg/sandboxprovider"
)

const providerKey = "containerd.runtime.sandbox.provider.v1.ProviderConfig"
const providerFile = "sandbox-provider.socket"

func prepareProvider(ctx context.Context, bundle, socket string, r *api.CreateSandboxRequest) (_ *types.SandboxNetwork, retErr error) {
	if !filepath.IsAbs(socket) {
		return nil, errors.New("provider socket must be absolute")
	}
	root, err := os.OpenRoot(bundle)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Write intent before sending the RPC. A crash after rename is indistinguishable
	// from a lost response, so ReleaseSandbox must accept unknown IDs.
	file, err := root.OpenFile(providerFile+".tmp", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, err = file.WriteString(socket)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	if err = root.Rename(providerFile+".tmp", providerFile); err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), initStopTimeout)
			defer cancel()
			retErr = errors.Join(retErr, ReleaseProvider(cleanup, bundle, r.GetSandboxID()))
		}
	}()
	return sandboxprovider.New(socket).PrepareSandbox(ctx, r)
}

// ReleaseProvider is shared by normal teardown and the separate shim delete process.
func ReleaseProvider(ctx context.Context, bundle, id string) error {
	root, err := os.OpenRoot(bundle)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := root.ReadFile(providerFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := sandboxprovider.New(string(data)).ReleaseSandbox(ctx, id); err != nil {
		return err
	}
	return root.Remove(providerFile)
}
