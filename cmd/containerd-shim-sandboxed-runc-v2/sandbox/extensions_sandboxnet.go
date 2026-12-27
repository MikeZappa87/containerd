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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	api "github.com/containerd/containerd/api/runtime/sandbox/v1"
	"github.com/containerd/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const planKey = "sandboxnet.v1.NetworkConfig"

// Only the opt-in runtime delegates CRI sandboxes. The installed helper
// interprets the versioned CRI metadata and selects a trusted node provider.
func prepareExtensions(ctx context.Context, inst *instance, r *api.CreateSandboxRequest) error {
	cfg := inst.cfg
	extensions := r.GetSandbox().GetExtensions()
	metadata, cri := extensions["metadata"]
	plan, native := extensions[planKey]
	if cri && native {
		return errors.New("ambiguous sandbox network intent")
	}
	if !cri && !native {
		return errors.New("missing sandbox network intent")
	}
	if cfg.HostNetwork || cfg.NetNSPath == "" || cfg.ID == "" {
		return errors.New("private network namespace required")
	}
	if native {
		inst.extensionInfo = map[string]string{planKey: preparePlan(ctx, cfg.ID, plan, cfg.NetNSPath)}
		return nil
	}
	if metadata == nil || metadata.TypeUrl != "github.com/containerd/cri/pkg/store/sandbox/Metadata" {
		return errors.New("missing or unexpected CRI sandbox metadata")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	helper := filepath.Join(filepath.Dir(exe), "sandboxnet-node")
	invoke := func(ctx context.Context, op string, data []byte) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, helper, op, cfg.ID, cfg.NetNSPath)
		cmd.Stdin = bytes.NewReader(data)
		if _, err := cmd.Output(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				log.G(ctx).WithField("sandbox", cfg.ID).WithField("operation", op).Warnf("network helper: %.512s", exit.Stderr)
			}
			return fmt.Errorf("sandbox network %s: %w", op, err)
		}
		return nil
	}
	release := func(ctx context.Context) error { return invoke(ctx, "release", nil) }
	if err := invoke(ctx, "prepare", metadata.Value); err != nil {
		return errors.Join(err, release(context.WithoutCancel(ctx)))
	}
	inst.releaseExtension = release
	return nil
}

// The installed helper and runtime supply all privileged inputs.
func preparePlan(ctx context.Context, id string, raw *anypb.Any, path string) string {
	if raw == nil || path == "" || id == "" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	data, err := proto.Marshal(raw)
	if err != nil {
		return ""
	}
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "sandboxctl"), "-id", id, "-target", path, "-timeout", "8s", "apply-extension")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		log.G(ctx).WithError(err).Warn("network plan unacknowledged")
		return "rejected"
	}
	return string(out)
}
