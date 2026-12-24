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
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	networkservice "github.com/containernetworking/cni/networkservice/v2"
	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/stretchr/testify/require"
	"github.com/vishvananda/netlink"
	"google.golang.org/grpc"

	"github.com/containerd/containerd/v2/internal/cri/server/networkpoc"
	"github.com/containerd/containerd/v2/pkg/netns"
)

func TestSandboxNetwork(t *testing.T) {
	id := strings.Repeat("a", 64)
	name, host, pod, err := sandboxNetwork(id)
	require.NoError(t, err)
	require.LessOrEqual(t, len(name), 15)
	require.True(t, host.Contains(pod.IP))
	require.NotEqual(t, host.IP.String(), pod.IP.String())
	_, _, _, err = sandboxNetwork("bad-id")
	require.Error(t, err)
}

func TestRoutesOverlap(t *testing.T) {
	_, subnet, err := net.ParseCIDR("198.18.1.0/30")
	require.NoError(t, err)
	for _, tc := range []struct {
		name     string
		cidr     string
		overlaps bool
	}{
		{name: "default", cidr: "0.0.0.0/0"},
		{name: "same subnet", cidr: "198.18.1.0/30", overlaps: true},
		{name: "larger subnet", cidr: "198.18.0.0/16", overlaps: true},
		{name: "smaller subnet", cidr: "198.18.1.2/32", overlaps: true},
		{name: "different subnet", cidr: "192.168.1.0/24"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, route, err := net.ParseCIDR(tc.cidr)
			require.NoError(t, err)
			require.Equal(t, tc.overlaps, routesOverlap(subnet, route))
		})
	}
	require.False(t, routesOverlap(subnet, nil))
}

func TestNetworkServiceIntegration(t *testing.T) {
	if os.Getenv("CONTAINERD_NETWORK_POC_INTEGRATION") != "1" {
		t.Skip("requires an isolated Linux test environment with network administration privileges")
	}
	target, err := netns.NewNetNS(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, target.Remove()) })

	socket := filepath.Join(t.TempDir(), "network.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	server := grpc.NewServer()
	networkservice.RegisterNetworkServiceServer(server, &networkServer{})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	client, err := networkpoc.NewClient(socket)
	require.NoError(t, err)
	require.NoError(t, client.Status(context.Background()))

	id := strings.Repeat("a", 64)
	name, hostIP, podIP, err := sandboxNetwork(id)
	require.NoError(t, err)
	ip, result, err := client.Setup(context.Background(), id, target.GetPath())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Remove(context.Background(), id, target.GetPath(), result)) })
	require.Equal(t, podIP.IP.String(), ip.String())
	_, _, err = client.Setup(context.Background(), id, target.GetPath())
	require.Error(t, err)

	host, err := net.Listen("tcp4", net.JoinHostPort(hostIP.IP.String(), "0"))
	require.NoError(t, err)
	defer host.Close()
	err = ns.WithNetNSPath(target.GetPath(), func(ns.NetNS) error {
		conn, err := net.DialTimeout("tcp4", host.Addr().String(), 2*time.Second)
		if err != nil {
			return err
		}
		return conn.Close()
	})
	require.NoError(t, err)
	require.NoError(t, client.Remove(context.Background(), id, "", nil))
	require.NoError(t, client.Remove(context.Background(), id, target.GetPath(), result))
	_, _, err = client.Setup(context.Background(), id, target.GetPath())
	require.Error(t, err)
	_, err = netlink.LinkByName(name)
	require.Error(t, err)
}
