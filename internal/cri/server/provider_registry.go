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
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	health "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	provider "github.com/containerd/containerd/api/runtime/sandbox/provider/v1"
	criconfig "github.com/containerd/containerd/v2/internal/cri/config"
)

var providerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Registration advertises availability. Only operator policy grants ownership.
type providerRegistry struct {
	provider.UnimplementedProviderRegistrationServer
	dir       string
	policyDir string
	server    *grpc.Server
	mu        sync.Mutex
	slots     map[string]*registration
}
type registration struct {
	primary bool
	socket  string
	info    os.FileInfo
}

func newProviderRegistry(config criconfig.Config) *providerRegistry {
	slots := make(map[string]*registration)
	dynamic := false
	for _, handler := range config.Runtimes {
		if dynamicHandler(handler) {
			dynamic = true
		}
		if handler.SandboxProvider != "" {
			slots[handler.SandboxProvider] = nil
		}
	}
	if !dynamic && len(slots) == 0 {
		return nil
	}
	return &providerRegistry{policyDir: "/etc/containerd/sandbox-primary.d", dir: filepath.Dir(config.StateDir), slots: slots, server: grpc.NewServer()}
}

func (r *providerRegistry) start() (<-chan error, error) {
	dir := filepath.Join(r.dir, "sandbox-registration")
	for _, path := range []string{dir, filepath.Join(r.dir, "sandbox-providers")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(dir, "registration.sock")
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("unexpected registration file %q", path)
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	provider.RegisterProviderRegistrationServer(r.server, r)
	done := make(chan error, 1)
	go func() { done <- r.server.Serve(l) }()
	return done, nil
}

func (r *providerRegistry) Register(req *provider.RegisterRequest, stream provider.ProviderRegistration_RegisterServer) error {
	name := req.GetName()
	r.mu.Lock()
	_, ok := r.slots[name]
	r.mu.Unlock()
	if !providerID.MatchString(name) || (!ok && !req.PrimaryNetwork) {
		return status.Error(codes.PermissionDenied, "provider name not configured")
	}
	socket := filepath.Join(r.dir, "sandbox-providers", name+".sock")
	fi, err := os.Lstat(socket)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return status.Error(codes.FailedPrecondition, "provider socket missing or invalid")
	}
	entry := &registration{primary: req.PrimaryNetwork, socket: socket, info: fi}
	r.mu.Lock()
	if r.slots[name] != nil {
		r.mu.Unlock()
		return status.Error(codes.AlreadyExists, "provider already registered")
	}
	r.slots[name] = entry
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if !ok {
			delete(r.slots, name)
		} else {
			r.slots[name] = nil
		}
		r.mu.Unlock()
	}()
	if err := stream.Send(&provider.RegisterResponse{}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (r *providerRegistry) resolve(ctx context.Context, name string) (string, error) {
	return r.lookup(ctx, name, false)
}

func (r *providerRegistry) lookup(ctx context.Context, name string, primary bool) (string, error) {
	r.mu.Lock()
	entry := r.slots[name]
	r.mu.Unlock()
	if entry == nil || (primary && !entry.primary) {
		return "", status.Errorf(codes.Unavailable, "sandbox provider %q not registered", name)
	}
	target := url.URL{Scheme: "unix", Path: entry.socket}
	conn, err := grpc.NewClient(target.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return "", err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := health.NewHealthClient(conn).Check(ctx, &health.HealthCheckRequest{Service: provider.SandboxProvider_ServiceDesc.ServiceName})
	if err != nil || result.GetStatus() != health.HealthCheckResponse_SERVING {
		return "", status.Errorf(codes.Unavailable, "sandbox provider %q not serving", name)
	}
	fi, err := os.Lstat(entry.socket)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slots[name] != entry || err != nil || !os.SameFile(fi, entry.info) {
		return "", status.Errorf(codes.Unavailable, "sandbox provider %q changed during selection", name)
	}
	return entry.socket, nil
}

func dynamicHandler(handler criconfig.Runtime) bool {
	return goruntime.GOOS == "linux" && handler.Sandboxer == string(criconfig.ModeShim) && handler.SandboxProviderSocket == "" && handler.SandboxProvider == ""
}
