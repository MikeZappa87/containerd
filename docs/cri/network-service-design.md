# Draft: Pod and container network service

**Status:** Discussion draft

## Linux proof of concept

This branch includes an experimental, opt-in CRI integration and a small
gRPC network service. It uses the draft CNI network service v2 client and
protocol from a pinned experimental CNI fork; it does not implement the
complete v2 lifecycle or the illustrative protocol below.
The temporary Go module replacement applies to all CNI imports, including the
existing executable backend; the pinned fork also contains upstream CNI changes
after containerd's previous dependency version. It is not a production dependency.

On a dedicated Linux test host, build and run `cmd/network-service-poc` with
network administration privileges and an absolute Unix socket path. For
example:

```sh
go build -o /tmp/network-service-poc ./cmd/network-service-poc
sudo /tmp/network-service-poc -socket /run/containerd/network-poc.sock
```

Configure containerd to use the same socket:

```toml
[plugins.'io.containerd.cri.v1.runtime'.cni]
  grpc_network_socket = '/run/containerd/network-poc.sock'
```

An empty socket setting preserves the existing CNI backend. The POC requires
`CAP_NET_ADMIN` and `CAP_SYS_ADMIN`, and the socket is created with mode `0600`.
Do not enable it on a production node or an existing cluster. Start with a
fresh test environment; changing backends does not migrate existing sandboxes.
Stop and remove sandboxes created with the earlier private POC protocol before
switching to this version. The two POC protocols are not wire-compatible.

The service creates one veth pair per networked sandbox, with host and pod
addresses from a deterministic `/30` in `198.18.0.0/16`. It rejects conflicting
host routes and address collisions. The pod can communicate directly with its
host-side peer; there is no external routing, NAT, DNS connectivity, or
pod-to-pod network. Port mappings and bandwidth limits are rejected.
Explicitly isolated and host-network sandboxes retain their existing handling.

`NetworkReady` reflects service reachability and required capabilities. Setup
and teardown errors fail the CRI operation; cleanup is not silently discarded
when setup has no result. The sandbox metadata identifies the chosen backend so
an existing sandbox is not silently cleaned up by a different backend.

The POC does **not** implement the proposed durable journal, reconciliation,
multiple attachments, CDI/NRI changes, CHECK, GC, or restart readiness
guarantees. Operation revisions are tracked only in provider memory, and the
runtime ID and network configuration are POC-specific. It is not
production-safe: a crash can leave a veth, socket, or network allocation
requiring manual investigation and cleanup. Readiness does not validate
existing attachments, and an unavailable service does not isolate running
pods. The private subnet must not overlap any network used by the test host.
Results with unsupported device requirements, routes, DNS, or multiple
addresses are rejected rather than silently discarded.

To run the privileged provider integration test on an isolated Linux test
environment, set `CONTAINERD_NETWORK_POC_INTEGRATION=1` and run
`go test ./cmd/network-service-poc`. Do not run that test on a shared host.

## Summary

Define a runtime-agnostic network service protocol that can replace the
executable-based CNI integration. A container runtime calls a local service
over gRPC for sandbox network setup, teardown, status, and reconciliation.

The CNI project is a possible home for the protocol, client library, and
conformance tests. A network service and its providers implement the protocol
outside containerd. Containerd integrates it into its CRI lifecycle and reports
network readiness through the existing CRI API.

This document proposes behavior rather than a finalized API. Project ownership,
the relationship to the existing CNI specification, and integration details
require maintainer agreement.

## Motivation

Pod networking must participate in sandbox creation and teardown. A failed
setup must prevent a networked sandbox from becoming ready. A failed or
interrupted teardown must remain recoverable, including after the runtime,
network service, or node restarts.

Some network attachments also require container-level device access, such as
RDMA devices. The network allocation and container device configuration need
to remain consistent across container creation and recovery.

## Goals

- Support one or multiple network attachments per sandbox.
- Allow zero attachments for explicitly network-isolated sandboxes.
- Fail closed on required setup or readiness failures.
- Persist lifecycle and cleanup state across process and node restarts.
- Reconcile runtime intent, network service state, and actual resources.
- Return optional device requirements for container creation.
- Preserve the ability to integrate other runtimes without depending on
  containerd's metadata implementation.

## Non-goals

- Implement a specific network dataplane, IPAM system, or cross-node protocol.
- Automatically make existing executable-based CNI plugins compatible with the
  new protocol. A compatibility adapter is a separate option.
- Automatically block traffic from already-running workloads when the network
  service fails. That requires an additional enforcement design.
- Define Windows support in the initial proposal.

## Architecture and ownership

```text
Kubelet
   |
   | existing CRI API
   v
containerd CRI implementation
   | sandbox lifecycle, namespace, CRI status
   | runtime-owned sandbox metadata
   |
   | new local gRPC network protocol
   v
network service / new CNI library
   | durable network journal, reconciliation
   v
network provider(s)

container creation -> NRI/CDI integration -> OCI specification
```

The runtime owns sandbox lifecycle, runtime state, namespace creation, and the
decision to report success. The network service owns network operations and
their durable journal. Provider implementations remain outside containerd.

The exact distribution of the library, service, and providers is not decided.
In particular, whether this is a CNI version, a parallel CNI interface, or a
separate project needs discussion with CNI maintainers.

## Storage model

One possible implementation is a bbolt-backed journal provided by a new CNI
library and owned by the long-running network service. This is separate from
containerd's metadata database. Existing libcni already has an on-disk
attachment cache; the proposed journal would need stronger lifecycle and
recovery semantics and should not be assumed equivalent.

The service journal records attachment identity, operation identity, requested
configuration, state, results, and cleanup obligations. Records must be
committed before acknowledging a durable handoff or beginning an external
side effect, as applicable. The journal must live on persistent node storage,
with versioned schema and explicit migration, corruption, and disk-full
handling. An unavailable or unreadable journal prevents the service from
claiming readiness.

The runtime persists its own sandbox identity, intent, results needed for CRI,
and sufficient information to recover outstanding requests. It must not delete
its final cleanup record until cleanup is confirmed or the service has
durably acknowledged responsibility for it. The exact handoff contract needs
to be specified and tested.

An embedded library does not make bbolt a shared database service. A single
process should own a writable database and expose operations over its API;
other processes should not independently open it for writes. Separate service
instances require separate stores or an explicitly designed coordination
model. A runtime may instead implement the journal using its own storage, but
the protocol must not depend on containerd-specific database internals.

Neither a bbolt transaction nor a containerd metadata transaction can
atomically commit a gRPC response and network side effects. Durable records
support recovery; they do not guarantee exactly-once execution.

## Network protocol

The following operations describe responsibilities, not final RPC names:

| Operation | Purpose |
| --- | --- |
| Setup | Configure requested attachments and return network results and optional device requirements. |
| Teardown | Remove attachments and report completed or outstanding cleanup. |
| Status | Report service health, capability, and reconciliation readiness. |
| Reconcile | Compare runtime-owned sandbox intent with service journal and observed resources. |

Requests identify the runtime, sandbox, attachment, and operation, and carry
the network namespace reference and relevant configuration. Results identify
interfaces and addresses per attachment. A missing namespace must be
representable during teardown.

Define version and capability negotiation, timeouts, error classifications,
ownership of network results, and a way to handle duplicate or delayed
requests. Per-sandbox ordering or fencing must prevent an old setup from
recreating resources after teardown has started. Calls must not hold database
transactions open while waiting on remote operations.

An RPC timeout or disconnected client leaves the result unknown, not
necessarily failed. Reconciliation must inspect journal and provider state
before deciding whether to retry or clean up. Providers must document their
retry and inspection guarantees; arbitrary driver operations cannot be assumed
idempotent.

### Illustrative protobuf

This draft describes one attachment per setup or teardown call. The runtime
coordinates multiple attachments and makes the sandbox ready only when all
required attachments succeed. Names, field types, and package ownership are
provisional; this is not yet a compatibility commitment.

```proto
syntax = "proto3";

package cni.network.v1alpha1;

service NetworkService {
  rpc GetCapabilities(GetCapabilitiesRequest) returns (GetCapabilitiesResponse);
  rpc BeginSession(BeginSessionRequest) returns (BeginSessionResponse);
  rpc GetStatus(GetStatusRequest) returns (GetStatusResponse);
  rpc SetupAttachment(SetupAttachmentRequest) returns (SetupAttachmentResponse);
  rpc TeardownAttachment(TeardownAttachmentRequest) returns (TeardownAttachmentResponse);
  rpc GetAttachment(GetAttachmentRequest) returns (GetAttachmentResponse);
  rpc Reconcile(stream ReconcileRequest) returns (ReconcileResponse);
}

message GetCapabilitiesRequest {}

message GetCapabilitiesResponse {
  // Versions are protocol identifiers understood by the service.
  repeated string supported_versions = 1;
  repeated string capabilities = 2;
}

message BeginSessionRequest {
  // Stable across restarts of the same runtime instance on this node.
  string runtime_id = 1;
  string protocol_version = 2;
}

message BeginSessionResponse {
  // Allocated and persisted by the service. A new session fences older ones.
  uint64 session_epoch = 1;
}

message Session {
  string runtime_id = 1;
  uint64 session_epoch = 2;
}

message GetStatusRequest {
  Session session = 1;
}

message GetStatusResponse {
  bool ready = 1;
  string reason = 2;
  string message = 3;
}

message AttachmentKey {
  string sandbox_id = 1;
  string attachment_id = 2;
}

message Operation {
  Session session = 1;
  AttachmentKey attachment = 2;
  // Stable when retrying the same operation.
  string operation_id = 3;
  // Monotonically increasing per attachment, persisted by the runtime.
  uint64 revision = 4;
}

message Sandbox {
  string id = 1;
  string name = 2;
  string namespace = 3;
  string uid = 4;
  string network_namespace_path = 5;
  map<string, string> labels = 6;
  map<string, string> annotations = 7;
  DNSConfig dns = 8;
  repeated PortMapping port_mappings = 9;
  Bandwidth bandwidth = 10;
  string cgroup_parent = 11;
}

message PortMapping {
  string host_ip = 1;
  uint32 host_port = 2;
  uint32 container_port = 3;
  PortProtocol protocol = 4;
}

enum PortProtocol {
  PORT_PROTOCOL_UNSPECIFIED = 0;
  PORT_PROTOCOL_TCP = 1;
  PORT_PROTOCOL_UDP = 2;
  PORT_PROTOCOL_SCTP = 3;
}

message Bandwidth {
  uint64 ingress_bits_per_second = 1;
  uint64 egress_bits_per_second = 2;
}

message AttachmentConfig {
  string network_name = 1;
  string interface_name = 2;
  // Identifies the format of the opaque provider-specific configuration.
  string config_type = 3;
  bytes config = 4;
}

message SetupAttachmentRequest {
  Operation operation = 1;
  Sandbox sandbox = 2;
  AttachmentConfig config = 3;
}

message SetupAttachmentResponse {
  AttachmentResult result = 1;
}

message AttachmentResult {
  repeated NetworkInterface interfaces = 1;
  repeated IPAddress addresses = 2;
  repeated Route routes = 3;
  DNSConfig dns = 4;
  repeated DeviceRequirement devices = 5;
}

message NetworkInterface {
  string name = 1;
  string mac_address = 2;
  uint32 mtu = 3;
}

message IPAddress {
  string interface_name = 1;
  // Address and prefix length, for example 192.0.2.10/24.
  string cidr = 2;
  string gateway = 3;
}

message Route {
  string destination_cidr = 1;
  string gateway = 2;
  string interface_name = 3;
}

message DNSConfig {
  repeated string servers = 1;
  repeated string search_domains = 2;
  repeated string options = 3;
}

message DeviceRequirement {
  repeated string cdi_devices = 1;
  oneof target {
    ContainerNames container_names = 2;
    bool all_containers = 3;
  }
}

message ContainerNames {
  repeated string names = 1;
}

message TeardownAttachmentRequest {
  Operation operation = 1;
  // May be empty when the namespace no longer exists.
  string network_namespace_path = 2;
}

message TeardownAttachmentResponse {
  CleanupDisposition disposition = 1;
}

enum CleanupDisposition {
  CLEANUP_DISPOSITION_UNSPECIFIED = 0;
  CLEANUP_DISPOSITION_COMPLETE = 1;
  CLEANUP_DISPOSITION_ACCEPTED = 2;
}

message GetAttachmentRequest {
  Session session = 1;
  AttachmentKey attachment = 2;
}

message GetAttachmentResponse {
  AttachmentState state = 1;
  uint64 revision = 2;
  AttachmentResult result = 3;
  string reason = 4;
}

enum AttachmentState {
  ATTACHMENT_STATE_UNSPECIFIED = 0;
  ATTACHMENT_STATE_SETUP_PENDING = 1;
  ATTACHMENT_STATE_READY = 2;
  ATTACHMENT_STATE_CLEANUP_PENDING = 3;
  ATTACHMENT_STATE_CLEANED = 4;
  ATTACHMENT_STATE_UNKNOWN = 5;
}

message ReconcileRequest {
  oneof item {
    ReconcileHeader header = 1;
    ReconcileAttachment attachment = 2;
    ReconcileEnd end = 3;
  }
}

message ReconcileHeader {
  Session session = 1;
  string snapshot_id = 2;
}

message ReconcileAttachment {
  AttachmentKey attachment = 1;
  uint64 revision = 2;
  DesiredAttachmentState desired_state = 3;
  Sandbox sandbox = 4;
  AttachmentConfig config = 5;
}

enum DesiredAttachmentState {
  DESIRED_ATTACHMENT_STATE_UNSPECIFIED = 0;
  DESIRED_ATTACHMENT_STATE_PRESENT = 1;
  DESIRED_ATTACHMENT_STATE_ABSENT = 2;
}

message ReconcileEnd {
  uint64 attachment_count = 1;
}

message ReconcileResponse {
  string snapshot_id = 1;
  uint64 pending_attachments = 2;
}
```

### Draft protocol semantics

- **Sessions and ownership:** `runtime_id` identifies a stable runtime instance
  and scopes attachment keys. The service authenticates access to that scope;
  an identifier alone is not authorization. Beginning a session durably fences
  older sessions and sets the new session to not ready. A fenced client cannot
  start new operations. In-flight provider side effects must be drained or
  reconciled; an epoch alone cannot stop a driver already executing.
- **Operations:** the runtime persists operation IDs and per-attachment
  revisions before calls. Retries reuse the same ID, revision, and payload;
  reuse with different content fails. The service rejects stale revisions and
  persists its accepted revision. A later teardown fences earlier setup, but
  cleanup is not complete until earlier side effects have finished or have
  otherwise been accounted for.
- **Setup:** a successful response means the attachment is ready and its
  result has been durably recorded. Failure or timeout does not prove that no
  side effects occurred. The runtime retains the cleanup obligation and uses
  teardown or reconciliation rather than blindly repeating provider setup.
- **Teardown:** `COMPLETE` means cleanup is confirmed. `ACCEPTED` means the
  service has durably accepted the cleanup obligation and will continue
  retrying or report an unresolved failure even if the runtime removes the
  sandbox record. An unspecified disposition or failed RPC is not a handoff.
  Repeated teardown of an already-cleaned attachment returns `COMPLETE`.
- **Reconciliation:** after `BeginSession`, the runtime establishes a barrier
  for that runtime's network RPCs and streams one header, a complete inventory
  of its active and outstanding-cleanup attachments, then an end marker. New
  lifecycle intents may be recorded and queued, but are not sent until the
  snapshot has been accepted. The service accepts only a complete,
  internally consistent snapshot for the current session; a broken stream or
  count mismatch changes no inventory. The response acknowledges the
  snapshot, not completion of recovery. The service reconciles asynchronously;
  `GetStatus` remains not ready until the configured policy is satisfied.
  `PRESENT` expresses runtime intent, not proof that setup succeeded or
  permission to blindly repeat setup.
  Accepted cleanup obligations remain owned by the service even if omitted
  from later runtime inventories. Absence from a snapshot alone is not
  authority to delete an attachment.
- **Results:** device targets must be explicit; `all_containers` is valid only
  when true. The runtime validates targets and CDI references against
  authorized allocation policy before injection. A provider response alone is
  not authorization to expose a device to an arbitrary container.
- **Errors and status:** malformed requests, conflicting retries, fenced
  sessions, and provider failures return explicit gRPC errors. Neither
  `NOT_FOUND` nor an RPC timeout by itself proves network cleanup. The runtime
  treats a missing, failed, or stale status response as not ready. Precise
  error codes, status freshness, configuration formats, provider selection,
  and retention of completed-operation tombstones remain to be specified.

## Sandbox setup

For a sandbox requiring a pod network:

1. The runtime creates a sandbox record and network namespace.
2. The runtime persists intent for each requested attachment.
3. It invokes setup and waits for required attachments to complete.
4. It validates and persists results, including the primary and additional IPs
   and any applicable device requirements.
5. Only then may sandbox creation complete successfully.

If setup fails, times out, or returns invalid data, the runtime returns an
error and initiates cleanup. Cleanup obligations remain durable even when
setup returned no result: the provider may already have allocated resources.

For an explicitly network-isolated sandbox, the runtime skips provider setup
and performs the required local namespace initialization. Host-network
sandboxes are a distinct case and do not have a pod network namespace to
configure. An unavailable service or absent configuration must never silently
convert a networked sandbox into an isolated sandbox.

For multiple attachments, the protocol must define ordering, identity,
partial failure, rollback, and IP selection. The initial implementation may
choose serial setup, provided it preserves the same failure guarantees.

## Sandbox teardown

The runtime first stops workload containers and the sandbox, then records
teardown intent and requests network cleanup. Teardown must work when the
network namespace has disappeared. Completed attachments are recorded
individually; unresolved cleanup remains durable and is retried or surfaced to
operators.

If the service cannot durably accept cleanup, the runtime retains the
obligation. Once accepted, the service must continue reconciliation even if the
runtime later removes the sandbox record. The protocol must define how
duplicate teardown requests and an already-cleaned attachment are handled.
Stopping workloads must not depend on the network service becoming available.

## Recovery and readiness

When the network service or runtime starts or reconnects:

1. Report network readiness as false until the configured recovery policy is
   satisfied.
2. Recover the runtime's sandbox records and the service's network journal.
3. Reconcile runtime intent against journaled operations and observed
   resources, including unknown setup outcomes and pending teardown.
4. Restore required CDI artifacts before allowing affected containers to be
   created.
5. Report readiness only when required service and reconciliation conditions
   hold.

Reconciliation must handle concurrent sandbox changes using an agreed
snapshot/barrier or equivalent sequencing mechanism. The runtime and service
must agree on authoritative ownership before deleting apparent orphans.
Unresolvable inconsistencies remain visible and block the affected operation;
the protocol must define their effect on node-wide readiness.

After a node reboot, a persisted namespace path may no longer be valid.
Recovery must check the actual sandbox and namespace state rather than
recreating networking for a presumed-live sandbox solely from old metadata.

Readiness is not traffic enforcement. Existing workloads may continue to have
network access when the service is down. Stronger fail-closed behavior for
running workloads is an open, separate requirement.

## CDI and container creation

Setup may return typed references to CDI devices and the information needed to
associate them with eligible containers. Container creation applies those
requirements using CDI, potentially through NRI. A missing or unresolved
required device must fail container creation.

Containerd's current CDI integration resolves devices from specification
files in configured directories. The network service may generate such files,
including regenerating volatile files after restart. Persisted references alone
are not CDI definitions. A metastore-backed CDI resolver would require
additional integration work.

The design must define how container eligibility is authorized, who owns CDI
files, how shared files are updated and removed safely, and how multiple
attachments' requirements interact. Kubernetes device allocation and
scheduling may also need integration. A required NRI plugin can help gate
container creation, but NRI teardown notifications are not a substitute for
durable network cleanup.

## CRI API impact

No CRI API or protobuf change is required for the proposed baseline. The
containerd CRI implementation must change:

- `RunPodSandbox` invokes the network service and fails if required setup
  fails.
- `StopPodSandbox` and removal coordinate durable network cleanup.
- `Status` reports the existing `NetworkReady` condition from service and
  recovery state.
- `PodSandboxStatus` reports the existing primary and additional IP fields.
- The existing isolated-pod field and runtime feature advertisement can
  represent supported explicitly isolated sandboxes.

This assumes attachment selection can be supplied by runtime or service
configuration or another existing integration. CRI's single node-wide
`NetworkReady` condition does not expose a typed per-provider readiness model,
and the existing network status does not describe full per-attachment topology.
Typed per-pod attachment requests, richer standardized status, or new kubelet
behavior could require changes to CRI and possibly Kubernetes APIs.

Pod annotations are available to the runtime, but CRI says they generally
should not influence runtime behavior and recommends typed fields where
possible. They must be preserved unmodified and are not assumed to be a
standardized or trusted attachment-selection API in this proposal.

## Compatibility, security, and rollout

- Keep the existing CNI backend as the default until an explicit migration
  decision; enable the new service separately.
- Define ownership and teardown of existing attachments during upgrades,
  rollback, and backend changes. Do not send legacy attachments to a new
  provider without a documented migration contract.
- Restrict the local socket, journal, and CDI files to trusted components.
  Network providers and device injection have privileged host effects.
- Negotiate protocol versions and capabilities; version persistent records.
- Coordinate scope and API review with both CNI and containerd maintainers.
  Containerd's [scope](../../SCOPE.md) places network interface management
  outside its core scope.

## Alternatives

1. **CNI executable to gRPC adapter:** avoids initial containerd changes and
   preserves compatibility at the runtime boundary, but does not by itself
   provide the proposed runtime recovery and readiness integration.
2. **Containerd-owned metadata journal:** keeps intent close to sandbox state,
   but is runtime-specific and still cannot atomically commit provider side
   effects. It can coexist with a service-owned journal if ownership and
   reconciliation are explicit.
3. **NRI-only integration:** useful for container adjustments, but unsuitable as
   the sole network lifecycle mechanism because existing CRI teardown continues
   after NRI notification failures.

## Validation

- Exercise isolated, host-network, single-attachment, and multi-attachment
  sandboxes.
- Inject failures before and after each persistence and provider side effect,
  including lost responses and concurrent setup/teardown.
- Restart the service, containerd, and node during each lifecycle phase.
- Verify pending cleanup survives sandbox removal and an absent namespace.
- Test database lock, corruption, disk-full, schema upgrade, and recovery
  behavior.
- Verify readiness, fail-closed setup, CDI regeneration, missing devices, and
  NRI unavailability.
- Test upgrade, rollback, and coexistence with legacy CNI-managed sandboxes.

## Open questions

1. Does multiple attachment support require multiple independent services, or
   one service coordinating multiple providers?
2. Which party selects attachments and primary IPs, and how is that expressed
   without a CRI API change?
3. What precise reconciliation conditions determine node-wide readiness?
4. What evidence is sufficient to durably hand off cleanup to the service?
5. Which containers receive a device, and how do Kubernetes allocation and
   scheduling participate?
6. Must already-running workloads lose traffic when the service fails?
7. Should the protocol extend CNI, live alongside it, or be a separate project?
