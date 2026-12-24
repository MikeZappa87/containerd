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
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	networkservice "github.com/containernetworking/cni/networkservice/v2"
)

// RuntimeID scopes this experimental provider to the containerd POC.
const RuntimeID = "containerd-network-poc"

const (
	requestTimeout = 5 * time.Second
	interfaceName  = "eth0"
)

// Client calls the experimental local network service.
type Client struct {
	address string
}

func NewClient(address string) (*Client, error) {
	if !filepath.IsAbs(address) {
		return nil, fmt.Errorf("network service socket must be an absolute path: %q", address)
	}
	return &Client{address: address}, nil
}

func closeClient(client *networkservice.Client, retErr *error) {
	*retErr = errors.Join(*retErr, client.Close())
}

func operation(id, name string, revision uint64) networkservice.OperationInfo {
	return networkservice.OperationInfo{
		Attachment: networkservice.AttachmentRef{RuntimeID: RuntimeID, ContainerID: id, InterfaceName: interfaceName},
		ID:         id + ":" + name,
		Revision:   revision,
	}
}

func networkInfo() networkservice.NetworkInfo {
	return networkservice.NetworkInfo{Name: RuntimeID, ConfigType: RuntimeID}
}

func checkStatus(ctx context.Context, client *networkservice.Client) error {
	result, err := client.GetStatus(ctx, RuntimeID)
	if err != nil {
		return fmt.Errorf("network service status: %w", err)
	}
	if !result.Ready {
		return fmt.Errorf("network service not ready: %s: %s", result.Reason, result.Message)
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (retErr error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	client, err := networkservice.NewClient(c.address)
	if err != nil {
		return fmt.Errorf("connect to network service: %w", err)
	}
	defer closeClient(client, &retErr)
	return checkStatus(ctx, client)
}

func (c *Client) Setup(ctx context.Context, id, path string) (ip net.IP, result *networkservice.Result, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	client, err := networkservice.NewClient(c.address)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to network service: %w", err)
	}
	defer closeClient(client, &retErr)
	if err := checkStatus(ctx, client); err != nil {
		return nil, nil, err
	}
	result, err = client.Add(ctx, networkservice.AddParams{
		Operation: operation(id, "add", 1),
		Sandbox:   networkservice.SandboxInfo{ID: id, NetworkNamespacePath: path},
		Network:   networkInfo(),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("network service setup: %w", err)
	}
	if len(result.Addresses) != 1 || result.Addresses[0].InterfaceName != interfaceName ||
		!result.Addresses[0].CIDR.Addr().Is4() || result.Addresses[0].CIDR.Addr().IsUnspecified() ||
		result.Addresses[0].CIDR.Addr().IsLoopback() || result.Addresses[0].Gateway.IsValid() ||
		len(result.Interfaces) != 1 || result.Interfaces[0].Name != interfaceName ||
		result.Interfaces[0].MACAddress != "" || result.Interfaces[0].MTU != 0 ||
		len(result.Routes) != 0 || len(result.Devices) != 0 ||
		len(result.DNS.Servers) != 0 || len(result.DNS.SearchDomains) != 0 || len(result.DNS.Options) != 0 {
		return nil, result, errors.New("network service returned a result unsupported by the single-attachment POC")
	}
	return net.IP(result.Addresses[0].CIDR.Addr().AsSlice()), result, nil
}

func (c *Client) Remove(ctx context.Context, id, path string, result *networkservice.Result) (retErr error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	client, err := networkservice.NewClient(c.address)
	if err != nil {
		return fmt.Errorf("connect to network service: %w", err)
	}
	defer closeClient(client, &retErr)
	err = client.Del(ctx, networkservice.DelParams{
		Operation:            operation(id, "del", 2),
		NetworkNamespacePath: path,
		PreviousResult:       result,
		Sandbox:              networkservice.SandboxInfo{ID: id, NetworkNamespacePath: path},
		Network:              networkInfo(),
	})
	if err != nil {
		return fmt.Errorf("network service remove: %w", err)
	}
	return nil
}
