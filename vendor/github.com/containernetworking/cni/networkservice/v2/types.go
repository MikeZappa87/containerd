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
	"net/netip"
)

// AttachmentRef identifies an attachment within a runtime.
type AttachmentRef struct {
	RuntimeID     string
	ContainerID   string
	InterfaceName string
}

// OperationInfo identifies a durable ADD or DEL operation.
type OperationInfo struct {
	Attachment AttachmentRef
	ID         string
	Revision   uint64
}

// SandboxInfo contains runtime-provided sandbox metadata.
type SandboxInfo struct {
	ID, Name, Namespace, UID string
	NetworkNamespacePath     string
	Labels, Annotations      map[string]string
	DNS                      DNSInfo
	PortMappings             []PortMappingInfo
	Bandwidth                *BandwidthInfo
	CgroupParent             string
}

type PortProtocolName string

const (
	TCP  PortProtocolName = "tcp"
	UDP  PortProtocolName = "udp"
	SCTP PortProtocolName = "sctp"
)

type PortMappingInfo struct {
	HostIP                  string
	HostPort, ContainerPort uint32
	Protocol                PortProtocolName
}

type BandwidthInfo struct {
	IngressBitsPerSecond, EgressBitsPerSecond uint64
}

type NetworkInfo struct {
	CNIVersion, Name, ConfigType string
	Config                       []byte
}

type RuntimeInfo struct {
	Args           map[string]string
	CapabilityArgs map[string]json.RawMessage
}

// AddParams contains the inputs for one network attachment.
type AddParams struct {
	Operation OperationInfo
	Sandbox   SandboxInfo
	Network   NetworkInfo
	Runtime   RuntimeInfo
}

// DelParams retains the original configuration for cleanup, including after
// a failed ADD. PreviousResult and NetworkNamespacePath may be absent.
// NetworkNamespacePath overrides the sandbox namespace path.
type DelParams struct {
	Operation            OperationInfo
	NetworkNamespacePath string
	PreviousResult       *Result
	Sandbox              SandboxInfo
	Network              NetworkInfo
	Runtime              RuntimeInfo
}

type CheckParams struct {
	Attachment     AttachmentRef
	Sandbox        SandboxInfo
	Network        NetworkInfo
	Runtime        RuntimeInfo
	PreviousResult *Result
}

// ValidAttachmentInfo is an attachment retained during a complete GC inventory.
type ValidAttachmentInfo struct {
	Attachment AttachmentRef
	Network    NetworkInfo
	Runtime    RuntimeInfo
}

type GCParams struct {
	RuntimeID string
	// ValidAttachments must be a complete inventory. Use an empty, non-nil
	// slice to indicate there are no valid attachments.
	ValidAttachments []ValidAttachmentInfo
}

// Result describes the fields representable by the network service protocol.
// It is not a lossless replacement for the versioned CNI result types.
type Result struct {
	Interfaces []InterfaceInfo
	Addresses  []AddressInfo
	Routes     []RouteInfo
	DNS        DNSInfo
	Devices    []DeviceInfo
}

type InterfaceInfo struct {
	Name, MACAddress string
	MTU              uint32
}

type AddressInfo struct {
	InterfaceName string
	CIDR          netip.Prefix
	Gateway       netip.Addr
}

type RouteInfo struct {
	Destination   netip.Prefix
	Gateway       netip.Addr
	InterfaceName string
}

type DNSInfo struct {
	Servers, SearchDomains, Options []string
}

// DeviceInfo targets either all containers or a non-empty list of names.
type DeviceInfo struct {
	CDIDevices     []string
	ContainerNames []string
	AllContainers  bool
}

type CapabilitiesInfo struct {
	SupportedVersions, Capabilities []string
}

type StatusInfo struct {
	Ready           bool
	Reason, Message string
}

type State string

const (
	AddPending State = "add_pending"
	Ready      State = "ready"
	DelPending State = "del_pending"
	Deleted    State = "deleted"
	Unknown    State = "unknown"
)

type AttachmentInfo struct {
	State    State
	Revision uint64
	Result   *Result
	Reason   string
}
