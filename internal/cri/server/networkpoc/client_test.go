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

package networkpoc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	networkservice "github.com/containernetworking/cni/networkservice/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type fakeNetwork struct {
	networkservice.UnimplementedNetworkServiceServer
	add *networkservice.AddRequest
	del *networkservice.DelRequest
}

type notReadyNetwork struct {
	fakeNetwork
}

func (*notReadyNetwork) GetStatus(context.Context, *networkservice.StatusRequest) (*networkservice.StatusResponse, error) {
	return &networkservice.StatusResponse{Ready: false, Reason: "recovering"}, nil
}

func (*fakeNetwork) GetStatus(_ context.Context, req *networkservice.StatusRequest) (*networkservice.StatusResponse, error) {
	return &networkservice.StatusResponse{Ready: req.GetRuntimeId() == RuntimeID}, nil
}

func (s *fakeNetwork) Add(_ context.Context, req *networkservice.AddRequest) (*networkservice.AddResponse, error) {
	s.add = req
	result := &networkservice.NetworkResult{
		Interfaces: []*networkservice.NetworkInterface{{Name: "eth0"}},
		Addresses:  []*networkservice.IPAddress{{InterfaceName: "eth0", Cidr: "198.18.1.2/30"}},
	}
	if req.GetSandbox().GetId() == "unsupported" {
		result.Routes = []*networkservice.Route{{DestinationCidr: "0.0.0.0/0"}}
	}
	return &networkservice.AddResponse{Result: result}, nil
}

func (s *fakeNetwork) Del(_ context.Context, req *networkservice.DelRequest) (*networkservice.DelResponse, error) {
	s.del = req
	return &networkservice.DelResponse{}, nil
}

func TestClient(t *testing.T) {
	dir, err := os.MkdirTemp("", "network-poc-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(dir)) })
	socket := filepath.Join(dir, "network.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	server := grpc.NewServer()
	service := &fakeNetwork{}
	networkservice.RegisterNetworkServiceServer(server, service)
	go server.Serve(listener)
	t.Cleanup(server.Stop)

	client, err := NewClient(socket)
	require.NoError(t, err)
	require.NoError(t, client.Status(context.Background()))
	ip, result, err := client.Setup(context.Background(), "sandbox", "/netns")
	require.NoError(t, err)
	require.Equal(t, "198.18.1.2", ip.String())
	require.Equal(t, "sandbox:add", service.add.GetOperation().GetOperationId())
	require.EqualValues(t, 1, service.add.GetOperation().GetRevision())
	require.Equal(t, "sandbox", service.add.GetOperation().GetAttachment().GetContainerId())
	require.NoError(t, client.Remove(context.Background(), "sandbox", "/netns", result))
	require.Equal(t, "sandbox:del", service.del.GetOperation().GetOperationId())
	require.EqualValues(t, 2, service.del.GetOperation().GetRevision())
	require.Equal(t, "198.18.1.2/30", service.del.GetPreviousResult().GetAddresses()[0].GetCidr())

	_, result, err = client.Setup(context.Background(), "unsupported", "/netns")
	require.ErrorContains(t, err, "unsupported")
	require.NotNil(t, result)

	server.Stop()
	require.Error(t, client.Status(context.Background()))
}

func TestClientRejectsRelativeSocket(t *testing.T) {
	_, err := NewClient("network.sock")
	require.ErrorContains(t, err, "absolute path")
}

func TestSetupRejectsNotReadyService(t *testing.T) {
	dir, err := os.MkdirTemp("", "network-poc-not-ready-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(dir)) })
	socket := filepath.Join(dir, "network.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	server := grpc.NewServer()
	networkservice.RegisterNetworkServiceServer(server, &notReadyNetwork{})
	go server.Serve(listener)
	t.Cleanup(server.Stop)

	client, err := NewClient(socket)
	require.NoError(t, err)
	_, _, err = client.Setup(context.Background(), "sandbox", "/netns")
	require.ErrorContains(t, err, "recovering")
}
