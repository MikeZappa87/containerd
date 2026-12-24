// Copyright 2026 CNI authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package networkservice

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
)

func attachmentMessage(a AttachmentRef) (*Attachment, error) {
	if a.RuntimeID == "" || a.ContainerID == "" || a.InterfaceName == "" {
		return nil, errors.New("runtime ID, container ID, and interface name are required")
	}
	return &Attachment{RuntimeId: a.RuntimeID, ContainerId: a.ContainerID, InterfaceName: a.InterfaceName}, nil
}

func operationMessage(op OperationInfo) (*Operation, error) {
	attachment, err := attachmentMessage(op.Attachment)
	if err != nil {
		return nil, err
	}
	if op.ID == "" || op.Revision == 0 {
		return nil, errors.New("operation ID and nonzero revision are required")
	}
	return &Operation{Attachment: attachment, OperationId: op.ID, Revision: op.Revision}, nil
}

func networkMessage(n NetworkInfo) *NetworkConfig {
	return &NetworkConfig{CniVersion: n.CNIVersion, NetworkName: n.Name, ConfigType: n.ConfigType, Config: n.Config}
}

func runtimeMessage(r RuntimeInfo) (*RuntimeConfig, error) {
	args := make(map[string][]byte, len(r.CapabilityArgs))
	for key, value := range r.CapabilityArgs {
		if !json.Valid(value) {
			return nil, fmt.Errorf("capability argument %q is not valid JSON", key)
		}
		args[key] = value
	}
	return &RuntimeConfig{CniArgs: r.Args, CapabilityArgs: args}, nil
}

func dnsMessage(d DNSInfo) *DNSConfig {
	return &DNSConfig{Servers: d.Servers, SearchDomains: d.SearchDomains, Options: d.Options}
}

func sandboxMessage(s SandboxInfo) (*Sandbox, error) {
	out := &Sandbox{
		Id: s.ID, Name: s.Name, Namespace: s.Namespace, Uid: s.UID,
		NetworkNamespacePath: s.NetworkNamespacePath, Labels: s.Labels, Annotations: s.Annotations,
		Dns: dnsMessage(s.DNS), CgroupParent: s.CgroupParent,
	}
	if s.Bandwidth != nil {
		out.Bandwidth = &Bandwidth{
			IngressBitsPerSecond: s.Bandwidth.IngressBitsPerSecond,
			EgressBitsPerSecond:  s.Bandwidth.EgressBitsPerSecond,
		}
	}
	for i, port := range s.PortMappings {
		var protocol PortProtocol
		switch port.Protocol {
		case TCP:
			protocol = PortProtocol_PORT_PROTOCOL_TCP
		case UDP:
			protocol = PortProtocol_PORT_PROTOCOL_UDP
		case SCTP:
			protocol = PortProtocol_PORT_PROTOCOL_SCTP
		default:
			return nil, fmt.Errorf("port mapping %d has unsupported protocol %q", i, port.Protocol)
		}
		out.PortMappings = append(out.PortMappings, &PortMapping{
			HostIp: port.HostIP, HostPort: port.HostPort, ContainerPort: port.ContainerPort, Protocol: protocol,
		})
	}
	return out, nil
}

func optionalResultMessage(result *Result) (*NetworkResult, error) {
	if result == nil {
		return nil, nil
	}
	out := &NetworkResult{Dns: dnsMessage(result.DNS)}
	for _, iface := range result.Interfaces {
		out.Interfaces = append(out.Interfaces, &NetworkInterface{Name: iface.Name, MacAddress: iface.MACAddress, Mtu: iface.MTU})
	}
	for i, address := range result.Addresses {
		if !address.CIDR.IsValid() {
			return nil, fmt.Errorf("address %d has invalid CIDR", i)
		}
		out.Addresses = append(out.Addresses, &IPAddress{
			InterfaceName: address.InterfaceName, Cidr: address.CIDR.String(), Gateway: optionalAddr(address.Gateway),
		})
	}
	for i, route := range result.Routes {
		if !route.Destination.IsValid() {
			return nil, fmt.Errorf("route %d has invalid destination", i)
		}
		out.Routes = append(out.Routes, &Route{
			DestinationCidr: route.Destination.String(), Gateway: optionalAddr(route.Gateway), InterfaceName: route.InterfaceName,
		})
	}
	for i, device := range result.Devices {
		if err := validateCDIDevices(device.CDIDevices); err != nil {
			return nil, fmt.Errorf("device %d: %w", i, err)
		}
		d := &DeviceRequirement{CdiDevices: device.CDIDevices}
		switch {
		case device.AllContainers && len(device.ContainerNames) == 0:
			d.Target = &DeviceRequirement_AllContainers{AllContainers: true}
		case !device.AllContainers && len(device.ContainerNames) > 0:
			for _, name := range device.ContainerNames {
				if name == "" {
					return nil, fmt.Errorf("device %d has an empty container name", i)
				}
			}
			d.Target = &DeviceRequirement_ContainerNames{ContainerNames: &ContainerNames{Names: device.ContainerNames}}
		default:
			return nil, fmt.Errorf("device %d must target all containers or a non-empty list of names", i)
		}
		out.Devices = append(out.Devices, d)
	}
	return out, nil
}

func optionalAddr(addr netip.Addr) string {
	if !addr.IsValid() {
		return ""
	}
	return addr.String()
}

func parseOptionalAddr(value string) (netip.Addr, error) {
	if value == "" {
		return netip.Addr{}, nil
	}
	return netip.ParseAddr(value)
}

func resultFromMessage(message *NetworkResult) (*Result, error) {
	if message == nil {
		return nil, errors.New("network result is missing")
	}
	out := &Result{}
	if dns := message.GetDns(); dns != nil {
		out.DNS = DNSInfo{Servers: dns.Servers, SearchDomains: dns.SearchDomains, Options: dns.Options}
	}
	for i, iface := range message.Interfaces {
		if iface == nil {
			return nil, fmt.Errorf("interface %d is missing", i)
		}
		out.Interfaces = append(out.Interfaces, InterfaceInfo{Name: iface.Name, MACAddress: iface.MacAddress, MTU: iface.Mtu})
	}
	for i, address := range message.Addresses {
		if address == nil {
			return nil, fmt.Errorf("address %d is missing", i)
		}
		cidr, err := netip.ParsePrefix(address.Cidr)
		if err != nil {
			return nil, fmt.Errorf("address %d CIDR: %w", i, err)
		}
		gateway, err := parseOptionalAddr(address.Gateway)
		if err != nil {
			return nil, fmt.Errorf("address %d gateway: %w", i, err)
		}
		out.Addresses = append(out.Addresses, AddressInfo{InterfaceName: address.InterfaceName, CIDR: cidr, Gateway: gateway})
	}
	for i, route := range message.Routes {
		if route == nil {
			return nil, fmt.Errorf("route %d is missing", i)
		}
		dst, err := netip.ParsePrefix(route.DestinationCidr)
		if err != nil {
			return nil, fmt.Errorf("route %d destination: %w", i, err)
		}
		gateway, err := parseOptionalAddr(route.Gateway)
		if err != nil {
			return nil, fmt.Errorf("route %d gateway: %w", i, err)
		}
		out.Routes = append(out.Routes, RouteInfo{Destination: dst, Gateway: gateway, InterfaceName: route.InterfaceName})
	}
	for i, device := range message.Devices {
		if device == nil {
			return nil, fmt.Errorf("device %d is missing", i)
		}
		if err := validateCDIDevices(device.CdiDevices); err != nil {
			return nil, fmt.Errorf("device %d: %w", i, err)
		}
		d := DeviceInfo{CDIDevices: device.CdiDevices}
		switch target := device.Target.(type) {
		case *DeviceRequirement_AllContainers:
			if !target.AllContainers {
				return nil, fmt.Errorf("device %d has false all-containers target", i)
			}
			d.AllContainers = true
		case *DeviceRequirement_ContainerNames:
			if target.ContainerNames == nil || len(target.ContainerNames.Names) == 0 {
				return nil, fmt.Errorf("device %d has no container names", i)
			}
			for _, name := range target.ContainerNames.Names {
				if name == "" {
					return nil, fmt.Errorf("device %d has an empty container name", i)
				}
			}
			d.ContainerNames = target.ContainerNames.Names
		default:
			return nil, fmt.Errorf("device %d has no target", i)
		}
		out.Devices = append(out.Devices, d)
	}
	return out, nil
}

func validateCDIDevices(devices []string) error {
	if len(devices) == 0 {
		return errors.New("CDI device references are required")
	}
	for _, device := range devices {
		if device == "" {
			return errors.New("CDI device reference must not be empty")
		}
	}
	return nil
}

func stateFromMessage(state AttachmentState) (State, error) {
	switch state {
	case AttachmentState_ATTACHMENT_STATE_ADD_PENDING:
		return AddPending, nil
	case AttachmentState_ATTACHMENT_STATE_READY:
		return Ready, nil
	case AttachmentState_ATTACHMENT_STATE_DEL_PENDING:
		return DelPending, nil
	case AttachmentState_ATTACHMENT_STATE_DELETED:
		return Deleted, nil
	case AttachmentState_ATTACHMENT_STATE_UNKNOWN:
		return Unknown, nil
	default:
		return "", fmt.Errorf("unsupported attachment state %d", state)
	}
}
