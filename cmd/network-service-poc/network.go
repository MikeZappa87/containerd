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

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sync"

	networkservice "github.com/containernetworking/cni/networkservice/v2"
	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/vishvananda/netlink"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/containerd/containerd/v2/internal/cri/server/networkpoc"
	"github.com/containerd/containerd/v2/pkg/cap"
)

const linkAliasPrefix = "containerd-network-poc:"

type networkServer struct {
	networkservice.UnimplementedNetworkServiceServer
	mu        sync.Mutex
	revisions map[string]uint64
}

func (s *networkServer) GetCapabilities(context.Context, *networkservice.GetCapabilitiesRequest) (*networkservice.GetCapabilitiesResponse, error) {
	return &networkservice.GetCapabilitiesResponse{SupportedVersions: []string{"2"}}, nil
}

func (s *networkServer) GetStatus(_ context.Context, req *networkservice.StatusRequest) (*networkservice.StatusResponse, error) {
	if req.GetRuntimeId() != networkpoc.RuntimeID {
		return nil, status.Error(codes.InvalidArgument, "unsupported runtime ID")
	}
	caps, err := cap.Current()
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "read service capabilities: %v", err)
	}
	if !slices.Contains(caps, "CAP_NET_ADMIN") || !slices.Contains(caps, "CAP_SYS_ADMIN") {
		return nil, status.Error(codes.FailedPrecondition, "network service needs CAP_NET_ADMIN and CAP_SYS_ADMIN")
	}
	return &networkservice.StatusResponse{Ready: true}, nil
}

func sandboxNetwork(id string) (string, *net.IPNet, *net.IPNet, error) {
	if len(id) != 64 {
		return "", nil, nil, errors.New("sandbox ID must be a 64-character hexadecimal string")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", nil, nil, fmt.Errorf("invalid sandbox ID: %w", err)
	}
	hash := sha256.Sum256([]byte(id))
	name := "gp" + hex.EncodeToString(hash[:6])
	network := net.IPv4(198, 18, hash[6], hash[7]&0xfc).To4()
	host := append(net.IP(nil), network...)
	pod := append(net.IP(nil), network...)
	host[3]++
	pod[3] += 2
	mask := net.CIDRMask(30, 32)
	return name, &net.IPNet{IP: host, Mask: mask}, &net.IPNet{IP: pod, Mask: mask}, nil
}

func routesOverlap(subnet, route *net.IPNet) bool {
	if route == nil {
		return false
	}
	if ones, bits := route.Mask.Size(); ones == 0 && bits == 32 {
		return false
	}
	return route.Contains(subnet.IP) || subnet.Contains(route.IP)
}

func validateOperation(op *networkservice.Operation, sandbox *networkservice.Sandbox, name string, revision uint64) (string, error) {
	attachment := op.GetAttachment()
	id := attachment.GetContainerId()
	if attachment.GetRuntimeId() != networkpoc.RuntimeID || attachment.GetInterfaceName() != "eth0" ||
		id != sandbox.GetId() || op.GetOperationId() != id+":"+name || op.GetRevision() != revision {
		return "", status.Error(codes.InvalidArgument, "unsupported POC attachment or operation")
	}
	return id, nil
}

func (s *networkServer) Add(ctx context.Context, req *networkservice.AddRequest) (_ *networkservice.AddResponse, retErr error) {
	id, err := validateOperation(req.GetOperation(), req.GetSandbox(), "add", 1)
	if err != nil {
		return nil, err
	}
	name, hostIP, podIP, err := sandboxNetwork(id)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if !filepath.IsAbs(req.GetSandbox().GetNetworkNamespacePath()) {
		return nil, status.Error(codes.InvalidArgument, "network namespace path must be absolute")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.revisions == nil {
		s.revisions = make(map[string]uint64)
	}
	if s.revisions[id] >= req.GetOperation().GetRevision() {
		return nil, status.Error(codes.FailedPrecondition, "stale or repeated ADD")
	}
	s.revisions[id] = req.GetOperation().GetRevision()
	target, err := ns.GetNS(req.GetSandbox().GetNetworkNamespacePath())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "open network namespace: %v", err)
	}
	defer target.Close()

	routes, err := netlink.RouteList(nil, netlink.FAMILY_V4)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list host routes: %v", err)
	}
	subnet := &net.IPNet{IP: hostIP.IP.Mask(hostIP.Mask), Mask: hostIP.Mask}
	for _, route := range routes {
		if routesOverlap(subnet, route.Dst) {
			return nil, status.Errorf(codes.FailedPrecondition, "network %s overlaps host route %s", subnet, route.Dst)
		}
	}

	link := &netlink.Veth{
		LinkAttrs:     netlink.LinkAttrs{Name: name},
		PeerName:      "eth0",
		PeerNamespace: netlink.NsFd(target.Fd()),
	}
	if err := netlink.LinkAdd(link); err != nil {
		return nil, status.Errorf(codes.Internal, "create veth: %v", err)
	}
	var created netlink.Link = link
	defer func() {
		if retErr != nil {
			if err := netlink.LinkDel(created); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove partially created veth %q: %w", name, err))
			}
		}
	}()
	host, err := netlink.LinkByName(name)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "find host veth: %v", err)
	}
	created = host
	if err := netlink.LinkSetAlias(host, linkAliasPrefix+id); err != nil {
		return nil, status.Errorf(codes.Internal, "set host veth ownership: %v", err)
	}
	if err := netlink.AddrAdd(host, &netlink.Addr{IPNet: hostIP}); err != nil {
		return nil, status.Errorf(codes.Internal, "assign host address: %v", err)
	}
	if err := netlink.LinkSetUp(host); err != nil {
		return nil, status.Errorf(codes.Internal, "bring host veth up: %v", err)
	}
	if err := target.Do(func(ns.NetNS) error {
		peer, err := netlink.LinkByName("eth0")
		if err != nil {
			return fmt.Errorf("find pod veth: %w", err)
		}
		if err := netlink.AddrAdd(peer, &netlink.Addr{IPNet: podIP}); err != nil {
			return fmt.Errorf("assign pod address: %w", err)
		}
		if err := netlink.LinkSetUp(peer); err != nil {
			return fmt.Errorf("bring pod veth up: %w", err)
		}
		return nil
	}); err != nil {
		return nil, status.Errorf(codes.Internal, "configure pod network: %v", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	return &networkservice.AddResponse{Result: &networkservice.NetworkResult{
		Interfaces: []*networkservice.NetworkInterface{{Name: "eth0"}},
		Addresses:  []*networkservice.IPAddress{{InterfaceName: "eth0", Cidr: podIP.String()}},
	}}, nil
}

func (s *networkServer) Del(ctx context.Context, req *networkservice.DelRequest) (*networkservice.DelResponse, error) {
	id, err := validateOperation(req.GetOperation(), req.GetSandbox(), "del", 2)
	if err != nil {
		return nil, err
	}
	name, _, _, err := sandboxNetwork(id)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if s.revisions == nil {
		s.revisions = make(map[string]uint64)
	}
	s.revisions[id] = req.GetOperation().GetRevision()
	if err := removeLink(id, name); err != nil {
		return nil, status.Errorf(codes.Internal, "remove host veth: %v", err)
	}
	return &networkservice.DelResponse{}, nil
}

func removeLink(id, name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		if _, ok := errors.AsType[netlink.LinkNotFoundError](err); ok {
			return nil
		}
		return fmt.Errorf("find host veth: %w", err)
	}
	if link.Attrs().Alias != linkAliasPrefix+id {
		return fmt.Errorf("refusing to remove unowned link %q with alias %q", name, link.Attrs().Alias)
	}
	if err := netlink.LinkDel(link); err != nil {
		return fmt.Errorf("remove host veth: %w", err)
	}
	return nil
}
