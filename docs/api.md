# API and access

This document covers the public mTLS HTTP/gRPC listeners, Terraform provider,
protobuf design, and the HTTP endpoint reference. The deeper design and
generation notes are in [api-design.md](api-design.md).

## Public mTLS API

`serve` starts two public mTLS listeners for API clients:

- `-mtls-addr` (default `:8443`, env `ROOKERY_MTLS_ADDR`) serves the generated
  HTTPS gateway API.
- `-grpc-mtls-addr` (default `:9443`, env `ROOKERY_GRPC_MTLS_ADDR`) serves the
  generated gRPC services, which is what the Terraform provider uses.

Both require a client certificate signed by the server's CA and, when
`-pki-client-dir` is set, present in the client certificate allowlist. The UI,
native routes, and certificate-management endpoints are not exposed on either
listener. Set either address empty to disable that listener. In the default
`managed` PKI mode, enabling either listener initializes the CA under
`-pki-dir`; `serve` fails at startup if that directory cannot be created. See
[Existing CA and certificates](#existing-ca-and-certificates) for using
certificates that were provisioned elsewhere.

The **Client certificates** item in the left sidebar (under **Access**) issues
client certificates:

- Download the CA certificate once and distribute it to clients.
- Issue a certificate for a client name; the client certificate, private key,
  and CA are shown once and can be downloaded or copied. Rookery never stores
  the private key.
- Revoke certificates from the list; revocation is checked on every TLS
  handshake (session tickets are disabled).

Administrators can also issue a certificate from the host without using the UI:

```bash
sudo rookery create-client-cert \
  -config /etc/rookery/config.yaml \
  -out-dir ./ops-laptop \
  ops-laptop
```

The command must use the same `-db` and PKI configuration as the running
server (`-pki-dir`, `-pki-mode`, the optional `-pki-ca-cert`/`-pki-ca-key`
paths, and `-pki-client-dir`); all can come from the YAML file. It requires an existing database and
CA private key and does not create either. It writes `ops-laptop.crt`, `ops-laptop.key`, and
`ops-laptop-ca.crt`; the private key is created with mode `0600` and is never
stored by Rookery. When `-pki-client-dir` is set, the public certificate is also
written there so the running server accepts it. Use `-days` to change the default 365-day validity (maximum
3650) and `-force` to overwrite existing files. `issue-client-cert` is an alias
for the same command. The certificate is recorded in the database, so it
appears in the UI list and can be revoked there, and it works immediately with
the running server.

The CA and server keys live under `-pki-dir` (default `/var/lib/rookery/pki`,
env `ROOKERY_PKI_DIR`) with `0700`/`0600` permissions. Protect and back up that
directory: losing the CA invalidates every issued client certificate and
changes the certificate clients must trust.
In managed mode the server certificate is generated for `localhost`, the
hostname, all host IP addresses, and any comma-separated `-mtls-sans` (env
`ROOKERY_MTLS_SANS`) entries; add public DNS names or IPs there if clients
connect through them.

## Existing CA and certificates

Set `-pki-mode existing` (env `ROOKERY_PKI_MODE`, YAML `api.pki_mode`) to load
mTLS material that was provisioned outside Rookery. The default files are
`ca.pem`, `ca-key.pem`, `server.pem`, and `server-key.pem` under `-pki-dir`.
Point at other files with `-pki-ca-cert`, `-pki-ca-key`, `-pki-server-cert`,
and `-pki-server-key` (env `ROOKERY_PKI_CA_CERT`, `ROOKERY_PKI_CA_KEY`,
`ROOKERY_PKI_SERVER_CERT`, `ROOKERY_PKI_SERVER_KEY`; YAML `api.pki_ca_cert`,
`api.pki_ca_key`, `api.pki_server_cert`, `api.pki_server_key`). Empty paths
default to the standard names inside `-pki-dir`.

In `existing` mode Rookery:

- Loads the CA certificate and, when present, the CA private key.
- Loads the server certificate and key and verifies that the certificate chains
  to the CA and is valid for server authentication. The certificate must be
  currently valid; expired or not-yet-valid material fails startup.
- Never creates, renews, rotates, or overwrites any file, and does not extend
  the server certificate for `-mtls-sans` or host IP changes.
- Accepts any client certificate signed by the CA unless `-pki-client-dir` is
  set, in which case only allowlisted public certificates are accepted. Client
  certificates are still recorded in the database when issued through Rookery;
  only recorded serials can be revoked from the UI/API.
- Requires the CA private key only for `create-client-cert` and
  `POST /api/pki/clients`. A server can run with `ca.pem` alone.

The server certificate's SANs are the operator's responsibility in this mode.
Include every DNS name and IP address clients use to reach the API. The
`-mtls-sans` value is not used for renewal or validation.

## Client certificate allowlist

By default Rookery accepts any client certificate that chains to its CA and is
not revoked. Set `-pki-client-dir` (env `ROOKERY_PKI_CLIENT_DIR`, YAML
`api.pki_client_dir`) to accept only client certificates whose public
certificate PEM exists under that directory. This applies in both PKI modes.

- The directory is scanned recursively for `.crt`, `.pem`, and `.cer` files.
  CA certificates and certificates without the client-auth usage are ignored.
- The presented client certificate must still chain to the CA and pass the
  revocation check. The allowlist is an additional requirement, not a
  replacement for chain validation.
- Certificates issued by Rookery (`POST /api/pki/clients` or
  `rookery create-client-cert`) are written to the directory and trusted
  immediately. The directory is reloaded when its mtime changes, so adding a
  public certificate is picked up on the next handshake without a restart.
  Replacing a file in place may not update the directory mtime; touch the
  directory or restart the API in that case.
- Leave the setting empty for the historical CA-wide client trust behavior.
  Enabling it on an existing deployment requires adding the public
  certificates of every client that should remain authorized.

Example HTTPS client:

```bash
curl --cert client.crt --key client.key --cacert ca.crt \
  https://api.example.com:8443/api/status
```

The local UI/API listener is still unauthenticated and should remain bound to
localhost or sit behind an access-controlled proxy.

## Terraform provider

`cmd/terraform-provider-rookery/` implements a Terraform provider that creates
Rookery resources over the public mTLS gRPC listener. It covers storage
backends, disks, media, networks and network pipes, vhost and host interfaces,
host taps, managed VPP addresses and interface route-table bindings, ACLs,
route tables and routes, typed DHCP/DNS/NAT44/BGP VNF resources, VMs (with optional cgroup class assignment),
host-wide cgroup settings and reusable classes, startup scripts,
host-interface takeover, and LightVM kernels, initramfs images, instances,
templates, and managed groups.
Kernel/initramfs resources can stream files from the Terraform host over mTLS
or register files already present on the Rookery host. Matching data sources
look up existing resources, and `rookery_status` exposes current readiness.
Configure
it with the CA, client certificate, and private key downloaded from the
**Client certificates** dialog:

```hcl
provider "rookery" {
  endpoint  = "api.example.com:9443"
  ca_file   = "ca.crt"
  cert_file = "client.crt"
  key_file  = "client.key"
}
```

The `linux-amd64` release archive contains a prebuilt
`terraform-provider-rookery_<version>_linux_amd64` binary, and the same binary
is published as a standalone release asset with its own SHA-256 file. Put it in a directory and
point Terraform `dev_overrides` at that directory. See
`cmd/terraform-provider-rookery/README.md` in the source tree for the resource
and data source list, local `dev_overrides` setup, import formats, and examples.


## Protobuf API design

The API design lives under `design/`. Proto files under `design/proto/rookery/v1`
define the request/response messages, HTTP annotations, and validation rules.
Generation uses `protoc` directly through the root Makefile; `buf` is not used.
Generated Go, gRPC, grpc-gateway, validation, and OpenAPI manifests are committed
under `design/gen` and `design/openapi`.

```bash
make proto-tools     # install pinned generator binaries
make proto-generate  # regenerate Go, gRPC, gateway, validation, OpenAPI
make proto-compile   # compile protos to a descriptor set
make proto-check     # verify committed generated output is current
```

Request validation is generated by `protoc-gen-validate` and runs in a gRPC
unary interceptor, which also covers HTTP gateway traffic. The gateway under
`internal/gateway` exposes system health/status, read-only list/get operations
for VMs, disks, disk throttle classes, media, networks, interfaces, ACLs, typed
VNF services, storage backends, and host interfaces, plus VM/disk/media/network/interface/ACL/storage writes, VM and LightVM
lifecycle actions and metrics, interface ACL assignment, storage disk import,
network lifecycle deletion, disk throttle class writes, troubleshoot/capture
services, and typed VNF writes.
64-bit JSON fields are emitted as numbers to match the existing REST API, and
creates/deletes use `201`/`204`. Typed VNF writes call the native lifecycle
service in `internal/lifecycle` so activation/reload/NAT behavior is shared
without an HTTP round trip. The main `serve` listener routes `/api` through the gateway;
`-gateway-addr` adds an optional second gateway listener and `-grpc-addr`
exposes direct gRPC with health checks and server reflection. WebSocket VNC,
LightVM console, and streamed pcap downloads are served by
`api.Server.NativeHandler`, which contains only those native routes plus the
static UI. The public mTLS HTTP listener additionally exposes the
token-authenticated `/ws/lightvm-console/{token}` route.


## Labels

All first-class inventory entities support free-form labels:

```text
vm, lightvm, lightvm_kernel, lightvm_initramfs, disk, media, network,
interface, vnf, acl, route_table, route, network_pipe, storage_backend,
host_tap, host_interface
```

Labels are stored separately from the entity records. A `PUT` replaces the
complete set, so clients always send the labels they want to keep. Labels are
trimmed, deduplicated, sorted, limited to 64 per entity and 64 characters each,
and cannot contain commas or control characters.

```bash
curl -X PUT http://127.0.0.1:8080/api/labels/vm/<uuid> \
  -H 'Content-Type: application/json' \
  -d '{"labels":["prod","web","critical"]}'

curl http://127.0.0.1:8080/api/labels/vm
```

The UI shows label chips on inventory rows and opens the label editor from the
row. Terraform resources and data sources expose a `labels` set and keep
labels in sync through the same API.

## HTTP API reference

| Method   | Path               | Description                       |
| -------- | ------------------ | --------------------------------- |
| `GET`    | `/api/healthz`     | Liveness and database check       |
| `GET`    | `/api/status`      | Thin pool and VPP readiness       |
| `GET`    | `/api/startup-script` | Get the Rookery startup script and its last execution result |
| `PUT`    | `/api/startup-script` | Configure the Rookery startup script (`enabled`, `script`) |
| `GET`    | `/api/vpp-startup-script` | Get the VPP connection startup script and its last execution result |
| `PUT`    | `/api/vpp-startup-script` | Configure the VPP startup script (`enabled`, `script`) |
| `GET`    | `/api/cgroup-settings` | Get host-wide cgroup v2 limits, classes, and runtime status |
| `PUT`    | `/api/cgroup-settings` | Apply host-wide cgroup v2 limits and classes |
| `GET`    | `/api/cgroup-usage` | Live memory, CPU, task, and I/O usage per cgroup node |
| `GET`    | `/api/storage-backends` | List registered storage backends |
| `POST`   | `/api/storage-backends` | Register an LVM thin-pool or kouja backend |
| `GET`    | `/api/storage-backends/{id}` | Get one storage backend |
| `PUT`    | `/api/storage-backends/{id}` | Update an unused backend |
| `DELETE` | `/api/storage-backends/{id}` | Delete a backend with no disks |
| `GET`    | `/api/storage-backends/{id}/importable-disks` | List existing thin volumes and registration state |
| `POST`   | `/api/storage-backends/{id}/import-disks` | Register existing thin volumes as disks |
| `POST`   | `/api/storage-backends/kouja/probe` | Validate unsaved kouja connection fields and list storage classes |
| `GET`    | `/api/disks`       | List all disks                    |
| `POST`   | `/api/disks`       | Create a thin-LVM disk, host passthrough disk, template, or provisioned template clone |
| `GET`    | `/api/disks/{id}`  | Get one disk                      |
| `PUT`    | `/api/disks/{id}`  | Update template/provisioning settings, the read-only flag, or the throttling class |
| `DELETE` | `/api/disks/{id}`  | Delete an unattached disk; remote kouja deletes return `202` and finish asynchronously. Add `?force=true` to drop a `deleting`/`delete_failed` record without backend cleanup |
| `GET`    | `/api/disk-throttle-classes` | List reusable QEMU disk throttling classes |
| `POST`   | `/api/disk-throttle-classes` | Create a throttling class |
| `GET`    | `/api/disk-throttle-classes/{id}` | Get one throttling class |
| `PUT`    | `/api/disk-throttle-classes/{id}` | Update a throttling class |
| `DELETE` | `/api/disk-throttle-classes/{id}` | Delete an unused throttling class |
| `GET`    | `/api/media`       | List installation media           |
| `POST`   | `/api/media`       | Register an existing ISO file     |
| `GET`    | `/api/media/{id}`  | Get one media entry               |
| `DELETE` | `/api/media/{id}`  | Remove an unused media entry      |
| `GET`    | `/api/lightvm/kernels` | List LightVM kernels          |
| `POST`   | `/api/lightvm/kernels` | Register an uploaded kernel file |
| `GET`    | `/api/lightvm/kernels/{id}` | Get one kernel          |
| `PUT`    | `/api/lightvm/kernels/{id}` | Update or replace a kernel |
| `DELETE` | `/api/lightvm/kernels/{id}` | Delete a kernel and its managed file |
| `GET`    | `/api/lightvm/initramfs` | List LightVM initramfs images |
| `POST`   | `/api/lightvm/initramfs` | Register an uploaded initramfs file |
| `GET`    | `/api/lightvm/initramfs/{id}` | Get one initramfs image |
| `PUT`    | `/api/lightvm/initramfs/{id}` | Update or replace an initramfs |
| `DELETE` | `/api/lightvm/initramfs/{id}` | Delete an initramfs and its managed file |
| `GET`    | `/api/lightvm/instances` | List LightVM definitions |
| `POST`   | `/api/lightvm/instances` | Create and start a LightVM |
| `GET`    | `/api/lightvm/instances/{id}` | Get one LightVM |
| `PUT`    | `/api/lightvm/instances/{id}` | Replace a LightVM definition |
| `DELETE` | `/api/lightvm/instances/{id}` | Delete a LightVM and release its disks and interfaces |
| `POST`   | `/api/lightvm/instances/{id}/start` | Start the LightVM QEMU process |
| `POST`   | `/api/lightvm/instances/{id}/stop` | Stop the LightVM QEMU process |
| `GET`    | `/api/lightvm/instances/{id}/metrics` | LightVM QEMU process CPU/memory/I/O, per-drive blockstats, and VPP vhost RX/TX telemetry |
| `POST`   | `/api/lightvm/instances/{id}/console-access` | Issue a time-limited WebSocket token for a LightVM console (maximum 24h) |
| `GET`    | `/api/lightvm/templates` | List LightVM templates |
| `POST`   | `/api/lightvm/templates` | Create a template and version 1 |
| `GET`    | `/api/lightvm/templates/{id}` | Get one template |
| `PUT`    | `/api/lightvm/templates/{id}` | Update template metadata |
| `DELETE` | `/api/lightvm/templates/{id}` | Delete an unpinned template |
| `GET`    | `/api/lightvm/templates/{id}/versions` | List template versions |
| `POST`   | `/api/lightvm/templates/{id}/versions` | Create an immutable version |
| `GET`    | `/api/lightvm/templates/{id}/versions/{version_id}` | Read one version |
| `GET`    | `/api/lightvm/groups` | List managed LightVM groups |
| `POST`   | `/api/lightvm/groups` | Create a group; members are asynchronous |
| `GET`    | `/api/lightvm/groups/{id}` | Get a group with members and counts |
| `PUT`    | `/api/lightvm/groups/{id}` | Update count, pause, version, or metadata |
| `DELETE` | `/api/lightvm/groups/{id}` | Delete a group; 204 empty, 202 with members |
| `DELETE` | `/api/lightvm/groups/{id}?force=true` | Force-delete a group |
| `POST`   | `/api/lightvm/groups/{id}/members/{member_id}/start` | Set member power intent running |
| `POST`   | `/api/lightvm/groups/{id}/members/{member_id}/stop` | Set member power intent stopped |
| `GET`    | `/ws/lightvms/{id}/console?console=<id>` | Native WebSocket proxy to the selected virtio console socket, first console when omitted (local listener only) |
| `GET`    | `/ws/lightvm-console/{token}` | Token-authenticated WebSocket proxy to a LightVM console; also exposed on the public mTLS HTTP listener |
| `POST`   | `/api/lightvm/uploads` | Native multipart upload (`kind`, `file`); local listener only |
| `DELETE` | `/api/lightvm/uploads?path=...` | Remove an abandoned managed upload |
| `GET`    | `/api/networks`    | List Rookery Networks (VPP bridge domains) |
| `POST`   | `/api/networks`    | Create a VPP bridge domain with IPv4/IPv6 CIDRs |
| `GET`    | `/api/networks/{id}` | Get one network                 |
| `PUT`    | `/api/networks/{id}` | Update a network's IPv4/IPv6 CIDRs |
| `GET`    | `/api/network-pipes` | List bridge-domain pipes |
| `POST`   | `/api/network-pipes` | Create a VPP pipe between two bridge domains (`network_a_id`, `network_b_id`) |
| `DELETE` | `/api/network-pipes/{id}` | Delete a bridge-domain pipe |
| `DELETE` | `/api/networks/{id}` | Delete a network, stopping its VNFs and removing its BVI/bridge domain |
| `GET`    | `/api/vpp/interfaces/{name}/addresses` | List Rookery-managed addresses on a VPP interface |
| `PUT`    | `/api/vpp/interfaces/{name}/addresses` | Replace the managed IPv4/IPv6 addresses on a VPP interface |
| `GET`    | `/api/vpp/interfaces/{name}/route-tables` | Get IPv4/IPv6 FIB bindings for a host interface or host tap |
| `PUT`    | `/api/vpp/interfaces/{name}/route-tables` | Set IPv4/IPv6 FIB bindings for a host interface, host tap, or pipe endpoint |
| `DELETE` | `/api/vpp/interfaces/{name}/route-tables` | Remove the explicit binding and restore the automatic default |

Network CIDRs can be changed with `PUT /api/networks/{id}` while the network has
no VNFs, host taps, legacy DHCP configuration, or BVI/gateway.

The VPP interface address PUT body accepts `addresses` (CIDR strings) and
`dhcp_client_enabled` (IPv4 DHCP client). The GET/PUT response also includes
`live_addresses`, `dhcp_client_configured`, `dhcp_client_status`, and
`status_detail` from the live VPP interface.
The VPP interface address GET/PUT also accepts the two endpoints of a
bridge-domain pipe (`pipe<instance>.0` and `.1`); their managed addresses are
removed when the pipe is deleted. The interface route-table GET/PUT applies to
host interfaces and host taps.
The request/response uses `ipv4_table_id`/`ipv6_table_id`; `0` selects the
default VRF. With no explicit binding, a host tap reports its network VRF;
saving the form creates an explicit override, including default (`0`).
`DELETE /api/vpp/interfaces/{name}/route-tables` removes that explicit override:
the interface returns to its network VRF (host taps) or the default table
(host interfaces). Vhost-user interfaces continue to use
`PUT /api/interfaces/{id}/route-tables`.
| `GET`    | `/api/host/interfaces` | List physical/external NICs, link state, and VPP host-interface correlation |
| `GET`    | `/api/host/block-devices` | List whole block devices for cgroup I/O limits |
| `GET`    | `/api/host/block-devices/attachable` | List disks, partitions, LVs, RAID arrays, and loop/ram/zram devices that can be passed through to VMs, with availability and registration state |
| `POST`   | `/api/host/interfaces/{name}/attach` | Take over a wired NIC into VPP and persist the attachment |
| `DELETE` | `/api/host/interfaces/{name}` | Detach a persisted host NIC from VPP |
| `GET`    | `/api/host/taps` | List persisted network-to-host taps (`?network_id=<id>` optional) |
| `POST`   | `/api/host/taps` | Create a network-to-host tap (`network_id`, optional `name`, `ipv4_address`) |
| `DELETE` | `/api/host/taps/{id}` | Delete a network-to-host tap |
| `GET`    | `/api/troubleshoot/vpp-graph` | Active VPP packet-processing node graph |
| `GET`    | `/api/troubleshoot/acl-counters` | Per-interface ACL rule-match counters |
| `POST`   | `/api/troubleshoot/trace` | Start a VPP packet trace (`node`, `count`) |
| `GET`    | `/api/troubleshoot/trace/nodes` | List all registered VPP graph nodes |
| `GET`    | `/api/troubleshoot/trace` | Read the current VPP trace buffer |
| `DELETE` | `/api/troubleshoot/trace` | Clear the VPP trace buffer |
| `GET`    | `/api/troubleshoot/capture/interfaces` | List VPP interfaces for capture |
| `GET`    | `/api/troubleshoot/capture` | Current capture status and retained files |
| `POST`   | `/api/troubleshoot/capture` | Start a capture (`interface`, `direction`, `max_bytes`, `snap_length`) |
| `POST`   | `/api/troubleshoot/capture/stop` | Stop the active capture |
| `GET`    | `/api/troubleshoot/capture/files` | List retained pcap files |
| `GET`    | `/api/troubleshoot/capture/files/{name}` | Download a pcap file |
| `DELETE` | `/api/troubleshoot/capture/files/{name}` | Delete a retained pcap file |
| `GET`    | `/api/pki/ca`      | Download the client CA certificate |
| `GET`    | `/api/labels/{entity_type}` | List labels for every entity of a type |
| `GET`    | `/api/labels/{entity_type}/{entity_id}` | Get one entity's labels |
| `PUT`    | `/api/labels/{entity_type}/{entity_id}` | Replace one entity's labels |
| `GET`    | `/api/pki/clients` | List issued and revoked client certificates |
| `POST`   | `/api/pki/clients` | Issue a client certificate (`name`, optional `days`) |
| `DELETE` | `/api/pki/clients/{id}` | Revoke a client certificate |
| `GET`    | `/api/acls`        | List ACL definitions              |
| `POST`   | `/api/acls`        | Create an ACL                     |
| `GET`    | `/api/acls/{id}`   | Get one ACL and its full rules    |
| `PUT`    | `/api/acls/{id}`   | Update an ACL                     |
| `DELETE` | `/api/acls/{id}`   | Delete an unassigned ACL          |
| `GET`    | `/api/route-tables` | List default and custom IP FIB/VRF tables |
| `POST`   | `/api/route-tables` | Create an IPv4 or IPv6 route table |
| `DELETE` | `/api/route-tables/{id}` | Delete an unassigned route table |
| `GET`    | `/api/route-tables/{id}/routes?ipv6=<bool>` | List static routes in a table |
| `POST`   | `/api/route-tables/{id}/routes` | Add a static route |
| `PUT`    | `/api/routes/{id}` | Edit a static route |

Route creation accepts the VPP route path options (`count`, `next_hop_table`,
`weight`, `udp_encap`, lookup tables, resolve flags, rx interfaces,
`out_labels`, and `drop`) in addition to prefix, next hop, egress, and
preference. `next_hop_table`, `ipv4_lookup_table`, and `ipv6_lookup_table`
accept Rookery route-table names; `default` selects table `0`. MPLS lookup
remains numeric. Numeric options are optional: omit one to leave it out of the
VPP command.
| `DELETE` | `/api/routes/{id}` | Delete a static route |
| `GET`    | `/api/route-tables/{id}/fib?ipv6=<bool>` | Inspect live VPP FIB entries, including dynamic routes |
| `GET`    | `/api/interfaces`  | List vhost-user interfaces        |
| `GET`    | `/api/interfaces/counters` | Cumulative VPP RX/TX counters for registered interfaces |
| `DELETE` | `/api/interfaces/counters` | Clear VPP interface counters |
| `POST`   | `/api/interfaces`  | Create a vhost-user interface      |
| `GET`    | `/api/interfaces/{id}` | Get one interface              |
| `PUT`    | `/api/interfaces/{id}` | Attach/detach to a VM          |
| `PUT`    | `/api/interfaces/{id}/acls` | Assign ordered ingress/egress ACL lists by name |
| `PUT`    | `/api/interfaces/{id}/route-tables` | Bind IPv4/IPv6 FIB tables |
| `DELETE` | `/api/interfaces/{id}` | Delete an unattached interface |
| `GET`    | `/api/vms`         | List all VMs                       |
| `POST`   | `/api/vms`         | Create a VM with an existing disk and start it |
| `GET`    | `/api/vms/{id}`    | Get one VM                         |
| `GET`    | `/api/vms/{id}/metrics` | QEMU process CPU/memory/I/O, per-drive blockstats, and VPP vhost RX/TX telemetry |
| `PUT`    | `/api/vms/{id}`    | Update VM settings                 |
| `DELETE` | `/api/vms/{id}`    | Delete a VM, freeing its disks     |
| `POST`   | `/api/vms/{id}/start` | Start the VM with QEMU/KVM      |
| `POST`   | `/api/vms/{id}/stop`  | Stop the VM                     |
| `POST`   | `/api/vms/{id}/resume` | Resume a QEMU VM paused by an I/O error |
| `POST`   | `/api/vms/{id}/ctrl-alt-del` | Send Ctrl+Alt+Del via QEMU's monitor |
| `POST`   | `/api/vms/{id}/reset` | Force a VM reset; power-cycles legacy VMs without a monitor |
| `GET`    | `/ws/vms/{id}/vnc`    | WebSocket proxy to the VM's VNC Unix socket |

VNFs use four typed services with their own parent, child, and runtime-read
routes; see [VNF services](#vnf-services). There is no `/api/vnfs` resource: the
retired path returns `404`.

The `/api/pki/*`, `/api/troubleshoot/capture/files/*`, VNC WebSocket, and
`/ws/lightvms/{id}/console` routes are native-only. They are available on the
local listener and are deliberately not exposed on the public mTLS gateway
listeners. The token-authenticated `/ws/lightvm-console/{token}` route is the
exception: the public mTLS HTTP listener exposes it alongside the gateway.

Create a root disk and, optionally, additional data disks:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/disks \
  -H 'Content-Type: application/json' \
  -d '{"name":"web-01-root","size_gb":40}'
curl -sS -X POST http://127.0.0.1:8080/api/disks \
  -H 'Content-Type: application/json' \
  -d '{"name":"web-01-data","size_gb":100}'
```

`POST /api/disks` accepts an optional `storage_backend_id`; omit it for the
default backend. LVM disks run `lvcreate` against the selected backend's thin
pool. kouja disks are created and exported by the kouja agent; their response
includes `source=kouja`, `protocol=iscsi`, a display-only `locator`, and empty
`device`. Delete a kouja disk with `DELETE /api/disks/{id}`; the API returns
`202 Accepted` and the reclaimer unexports and deletes the volume. A
`delete_failed` disk can be retried with the same DELETE call. If cleanup is
stuck or the backend is unreachable, `DELETE /api/disks/{id}?force=true` on a
disk already in `deleting` or `delete_failed` removes the inventory record
immediately. Force deletion does not contact the backend, so any remaining
remote volume must be removed there manually. Disk responses
include `attached_vm_id`/`attached_vm_name` or
`attached_lightvm_id`/`attached_lightvm_name` when exactly one workload owns
the disk, plus an `attachments` array that lists every owner. A read-write disk
has exactly one workload owner; attaching it to a second VM or LightVM is
rejected. Set `read_only=true` on create or update to make a disk shareable:
QEMU opens it read-only for every guest, and any number of VMs and LightVMs may
attach it. `read_only` may change only while the disk has no attachments, and
templates cannot be read-only. Every workload must release the disk before
deletion. Each `attachments` entry has `workload_kind` (`vm` or `lightvm`),
`workload_id`, `workload_name`, `position`, and `read_only`.

Disk throughput and IOPS limits are configured through reusable
`disk_throttle_classes` records. A disk may reference one class with
`throttle_class_id`; a zero or omitted value means unlimited. Classes support
total or read/write BPS and IOPS limits, burst maximums and lengths, and
`iops_size`. BPS values are bytes per second, IOPS values are operations per
second, burst lengths are seconds, and `iops_size` is bytes. A class must set at
least one positive BPS or IOPS base; total and read/write limits cannot be mixed
within one metric family. Rookery passes the configured values to QEMU as
`throttling.*` options, and they take effect the next time the VM starts. A
class edit therefore does not change a running QEMU process.

Templates cannot carry a class. Marking a disk as a template clears its class,
and an explicit class on a template is rejected. Deleting a class is blocked
while disks reference it; the conflict names the assigned disks. The Disks tab
shows the **Throttling classes** inventory and a **Throttling** disk action.
The API is also exposed as the Terraform `rookery_disk_throttle_class` resource
and data source, with assignment through `rookery_disk.throttle_class_id`.

The class feature is tested with QEMU 10.0.13; earlier versions are not
verified. QEMU recommends at least 2 MB/s (2,000,000 bytes/s) per disk; the API
does not enforce that recommendation because it is not a hard QEMU limit. A
class applies to each assigned disk independently, so a VM with N disks using
the same class can consume N times the class limit.

VM responses include `run_state` for running VMs. QEMU uses
`rerror=stop,werror=stop` for remote iSCSI drives, so a transport error pauses
the VM as `paused (io-error)` instead of silently dropping I/O. Use
`POST /api/vms/{id}/resume` (or the UI **Resume** action) after the storage path
recovers.

A `kouja` backend's `config.kouja` accepts `ca_pem`, `client_cert_pem`, and
`client_key_pem` as PEM content; the older `ca_file`, `client_cert_file`, and
`client_key_file` paths are still accepted when the PEM fields are empty. The
UI stores the content with the backend. A backend with `supports_templates` can also create a disk from another
disk marked as a template using `template_disk_id`; the backend's
`preparation_script` creates the clone LV/device. The clone size defaults to the
template size and may only be increased.
Existing thin volumes can be imported without running LVM commands:

```bash
curl -sS http://127.0.0.1:8080/api/storage-backends/1/importable-disks
curl -sS -X POST http://127.0.0.1:8080/api/storage-backends/1/import-disks \
  -H 'Content-Type: application/json' \
  -d '{"names":["old-root","old-data"]}'
```

Import only adds inventory rows in a transaction; it never creates, copies, or
resizes an LV. The list marks volumes that are already registered and reports
each volume's exact `size_bytes` alongside `size_gb` (rounded up to whole GB).
Deleting an imported disk is still destructive: it removes the underlying thin
volume.

Existing host block devices can also be passed through to a VM without any
LVM management. List candidates first; the response includes whole disks,
partitions, logical volumes, and software RAID arrays, plus whether each is
available and any existing disk registration:

```bash
curl -sS http://127.0.0.1:8080/api/host/block-devices/attachable
curl -sS -X POST http://127.0.0.1:8080/api/disks \
  -H 'Content-Type: application/json' \
  -d '{"name":"host-data","host_device":"/dev/mapper/vg-data"}'
```

`host_device` must be an absolute path to an existing block device. The API
derives `size_gb` and `size_bytes` from the device and rejects non-block paths,
read-only devices, devices that are mounted or used as swap, devices that back
another device-mapper or RAID object, and configured LVM thin pools. A whole
disk also cannot be registered if one of its partitions is already a
passthrough disk (and vice versa), so two guests cannot write the same sectors.
Rookery never creates, resizes, or deletes the underlying device; deleting the
disk record removes only the inventory entry and is blocked while a VM uses it.
Passthrough disks cannot be templates or template clones. They follow the normal
ownership rule: one read-write owner, or any number of read-only owners, and
QEMU opens them as raw block devices.

The response includes the LVM location:

```json
{
  "id": 1,
  "name": "web-01-root",
  "size_gb": 40,
  "vg": "vg0",
  "thin_pool": "rookery",
  "device": "/dev/vg0/web-01-root",
  "source": "lvm-thin"
}
```

A passthrough disk reports the registered path and exact size:

```json
{
  "id": 2,
  "name": "host-data",
  "size_gb": 100,
  "size_bytes": 107374182400,
  "device": "/dev/mapper/vg-data",
  "source": "host-device"
}
```

Then register an installation ISO (the file must already exist on the host):

```bash
curl -sS -X POST http://127.0.0.1:8080/api/media \
  -H 'Content-Type: application/json' \
  -d '{"name":"debian-13-netinst","path":"/srv/isos/debian-13.1.0-amd64-netinst.iso"}'
```

The server validates the path and records its size:

```json
{
  "id": 1,
  "name": "debian-13-netinst",
  "path": "/srv/isos/debian-13.1.0-amd64-netinst.iso",
  "size_bytes": 681574400
}
```

Then create a VM with one or more disk IDs and optional boot media:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/vms \
  -H 'Content-Type: application/json' \
  -d '{"name":"web-01","disk_ids":[1,2],"disk_serials":{"1":"root","2":"data"},"boot_media_id":1}'
```

The first disk ID is the boot disk. `disk_serials` is optional; each value
becomes the guest-visible virtio-blk serial for that disk, so the guest can
identify the root and data disks by role. Omit `boot_media_id` to boot from the disks
instead. The created VM has a UUID
`id`; use that UUID in all VM paths and in the console URL. Rookery starts the
VM as part of creation, so the response reports `status: "running"`. If QEMU
cannot start (for example when KVM is unavailable), the request fails with
`500` and the VM record is removed again.

Rookery persists the desired power state. A VM that was started comes back
automatically after an API restart or a host reboot; a VM that was stopped
explicitly stays down until it is started again. Stopping is always explicit:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/vms/<uuid>/stop
curl -sS -X POST http://127.0.0.1:8080/api/vms/<uuid>/start
```

Open the noVNC console at:

```text
http://127.0.0.1:8080/console.html?vm=<uuid>
```

The page connects to `ws://127.0.0.1:8080/ws/vms/<uuid>/vnc`. The server dials
QEMU's VNC Unix socket (`<run-dir>/<uuid>.vnc`) and proxies RFB frames directly;
no TCP VNC port is exposed. The console page uses noVNC v1.7.0, vendored under
`internal/webui/static/novnc` (no CDN). Its toolbar provides Ctrl+Alt+Del
(injected through QEMU's monitor, with a VNC key-event fallback), a forced Reset,
reconnect, and a virtual keyboard with sticky Ctrl/Alt/Shift/Super modifiers,
a full US key layout, function keys, and navigation keys. The **Paste** button
opens a clipboard dialog. **Type into VM** sends the text as US keyboard input,
which works without guest tools and is the reliable option for guests without a
clipboard agent. **Set clipboard** uses noVNC's `clipboardPasteFrom`; QEMU now
provides a `qemu-vdagent` virtio-serial channel, so guests with `spice-vdagent`
(or the Windows equivalent) can then paste normally. Clipboard text can also be
pasted manually into the dialog when browser clipboard permissions are blocked.
Type into VM supports printable ASCII, Tab, and Enter (up to 4096 characters);
use Set clipboard for Unicode or larger content. VMs started before the vdagent
channel was added need one restart to expose it. For clipboard support in a
Debian/Ubuntu guest, install `spice-vdagent`; Windows guests can use
`spice-guest-tools`. Guests without an agent should use **Type into VM**. The monitor socket is
`<run-dir>/<uuid>.monitor` and is only used by the server; it is never exposed
through the HTTP API.

If a VM was started by an older server and has no monitor socket, Ctrl+Alt+Del
falls back to VNC key events, and Reset performs a stop/start power cycle that
also recreates the VM with a monitor socket.

Create a Rookery Network, add a vhost-user interface, and attach it to a stopped
VM:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/networks \
  -H 'Content-Type: application/json' \
  -d '{"name":"lab","ipv4_cidr":"10.20.0.0/24","ipv6_cidr":"fd00:20::/64"}'

curl -sS -X POST http://127.0.0.1:8080/api/interfaces \
  -H 'Content-Type: application/json' \
  -d '{"name":"web-01-eth0","network_id":1}'

curl -sS -X PUT http://127.0.0.1:8080/api/interfaces/1 \
  -H 'Content-Type: application/json' \
  -d '{"attached_vm_id":"<uuid>"}'
```

Use `{"attached_vm_id":null}` to detach. The interface must be created while VPP
is ready, and the VM must be stopped when its attachment changes.

### VNF services

There is no `/api/vnfs` endpoint. Four typed services expose the VNF inventory,
and DHCPv4 and DHCPv6 share `DHCPVNFService` because they share one runtime. The
`vnfs` row is identity only (name, network, type, enable flag, tap/memif
metadata, timestamps); the typed parent tables hold the scalar configuration and
the child tables hold per-item rows. A create or update request never carries a
`type` or a nested configuration object, and a request addressed to the wrong
type returns `404`.

| Service | Parent routes |
| --- | --- |
| `DHCPVNFService` | `GET`/`POST /api/dhcp-vnfs`; `GET`/`PUT`/`DELETE /api/dhcp-vnfs/{id}`; `POST /api/dhcp-vnfs/{id}/restart`; `GET /api/dhcp-vnfs/{id}/leases` |
| `DNSVNFService` | `GET`/`POST /api/dns-vnfs`; `GET`/`PUT`/`DELETE /api/dns-vnfs/{id}`; `POST /api/dns-vnfs/{id}/restart`; `GET /api/dns-vnfs/{id}/record-views` |
| `NAT44VNFService` | `GET`/`POST /api/nat44-vnfs`; `GET`/`PUT`/`DELETE /api/nat44-vnfs/{id}`; `POST /api/nat44-vnfs/{id}/restart`; `GET /api/nat44-vnfs/{id}/sessions` |
| `BGPVNFService` | `GET`/`POST /api/bgp-vnfs`; `GET`/`PUT`/`DELETE /api/bgp-vnfs/{id}`; `POST /api/bgp-vnfs/{id}/restart`; `GET /api/bgp-vnfs/{id}/status` |

The parent lists accept `?network_id=<id>`; the DHCP list also accepts
`?family=dhcpv4` or `?family=dhcpv6`. Parent create and update requests carry
flat scalar fields only, never child arrays. Every parent response carries
`id`, `name`, `network_id`, `network_name`, `enabled`, `status`, `status_detail`,
`tap_sw_if_index`, `tap_host_name`, `created_at`, and `updated_at`, plus its
typed scalars and computed counts:

| Service | Extra response fields |
| --- | --- |
| DHCP | `family`, `gateway`, `range_start`, `range_end`, `lease_time`, `dns`, `bind_ip`, `transport`, `dns_vnf_id`, `dns_domain`, `dns_ttl`, `static_assignment_count`, `option_count`, `lease_count` |
| DNS | `forward`, `record_count`, `forwarder_count` |
| NAT44 | `gateway`, `outside_interface`, `outside_address`, `outside_gateway`, `nat44_pool`, `dnat_rule_count` |
| BGP | `transport`, `local_as`, `router_id`, `peer_as`, `peer_ip`, `local_ip`, `peer_gateway`, `multihop_ttl`, `passive`, `target_table_id`, `next_hop`, `advertised_prefix_count` |

`status` is `running`, `disabled`, or `degraded`; `status_detail` explains a
degraded runtime. The BGP `password` is write-only and sensitive: it is accepted
on create and update and is never returned by a read. `lease_time` is
canonicalized to a Go duration string, so a request value of `12h` reads back as
`12h0m0s`. A DNS record's `type` is upper-cased, and its `name` and any CNAME or
PTR target are stored lower-case with the trailing dot (a leading `*.` wildcard is
kept), so `alias.lab.test` reads back as `alias.lab.test.`; a CNAME cannot share
its name with another record, and a `ttl` of `0` reads back as `300`.

Child rows are independent resources. Each collection supports `GET` and `POST`
under `/{vnf_id}/...`; each item supports `GET`, `PUT`, and `DELETE` under
`/{vnf_id}/.../{child_id}`. The item path variables are `{assignment_id}`,
`{option_id}`, `{record_id}`, `{forwarder_id}`, `{rule_id}`, and `{prefix_id}`.

| Parent | Collection | Item | Item fields |
| --- | --- | --- | --- |
| DHCPv4 (static assignments are not available for DHCPv6) | `/api/dhcp-vnfs/{vnf_id}/static-assignments` | `/api/dhcp-vnfs/{vnf_id}/static-assignments/{assignment_id}` | `mac`, `ip` |
| DHCPv4/DHCPv6 | `/api/dhcp-vnfs/{vnf_id}/options` | `/api/dhcp-vnfs/{vnf_id}/options/{option_id}` | `code`, `format`, `value` |
| DNS | `/api/dns-vnfs/{vnf_id}/records` | `/api/dns-vnfs/{vnf_id}/records/{record_id}` | `name`, `type`, `value`, `ttl` |
| DNS | `/api/dns-vnfs/{vnf_id}/forwarders` | `/api/dns-vnfs/{vnf_id}/forwarders/{forwarder_id}` | `address`, `position` |
| NAT44 | `/api/nat44-vnfs/{vnf_id}/dnat-rules` | `/api/nat44-vnfs/{vnf_id}/dnat-rules/{rule_id}` | `protocol`, `external_port`, `local_ip`, `local_port` |
| BGP | `/api/bgp-vnfs/{vnf_id}/advertised-prefixes` | `/api/bgp-vnfs/{vnf_id}/advertised-prefixes/{prefix_id}` | `prefix` |

#### VNF parent examples

Create the DNS VNF first; the DHCP examples reference it with `dns_vnf_id`:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/dns-vnfs \
  -H 'Content-Type: application/json' \
  -d '{"name":"lab-dns","network_id":1,"enabled":true,"forward":true}'
```

Add a DHCPv4 VNF, then a DHCPv6 VNF (the family is immutable after creation;
DHCPv6 is normalized to the `tap` transport because it has no memif runtime):

```bash
curl -sS -X POST http://127.0.0.1:8080/api/dhcp-vnfs \
  -H 'Content-Type: application/json' \
  -d '{"name":"lab-dhcpv4","network_id":1,"family":"dhcpv4","enabled":true,
       "gateway":"10.20.0.1/24","range_start":"10.20.0.100",
       "range_end":"10.20.0.200","lease_time":"12h","dns":"10.20.0.2",
       "bind_ip":"10.20.0.2","transport":"shared","dns_vnf_id":1,
       "dns_domain":"lab.test","dns_ttl":300}'

curl -sS -X POST http://127.0.0.1:8080/api/dhcp-vnfs \
  -H 'Content-Type: application/json' \
  -d '{"name":"lab-dhcpv6","network_id":1,"family":"dhcpv6","enabled":true,
       "gateway":"fd00:20::1/64","range_start":"fd00:20::100",
       "range_end":"fd00:20::200","dns":"fd00:20::2","lease_time":"12h",
       "dns_vnf_id":1,"dns_domain":"lab.test","dns_ttl":300}'
```

A create returns `201` with a `Location` header and the stored parent. For the
DHCPv4 request above (with one static assignment, one option, and three active
leases):

```json
{
  "id": 2,
  "name": "lab-dhcpv4",
  "network_id": 1,
  "network_name": "lab",
  "family": "dhcpv4",
  "enabled": true,
  "gateway": "10.20.0.1/24",
  "range_start": "10.20.0.100",
  "range_end": "10.20.0.200",
  "lease_time": "12h0m0s",
  "dns": "10.20.0.2",
  "bind_ip": "10.20.0.2",
  "transport": "shared",
  "dns_vnf_id": 1,
  "dns_domain": "lab.test",
  "dns_ttl": 300,
  "static_assignment_count": 1,
  "option_count": 1,
  "lease_count": 3,
  "status": "running",
  "status_detail": "",
  "tap_sw_if_index": 0,
  "tap_host_name": "",
  "created_at": "2026-11-26T18:00:00Z",
  "updated_at": "2026-11-26T18:00:00Z"
}
```

Add a NAT44 VNF on a dedicated NAT network. The DNS server listens on the
network service address `.2` over IPv4 and IPv6 (UDP/TCP 53). The NAT44 outside
NIC must not carry the host default route; the API flushes its host addresses
and VPP takes it over.

```bash
curl -sS -X POST http://127.0.0.1:8080/api/networks \
  -H 'Content-Type: application/json' \
  -d '{"name":"nat","ipv4_cidr":"10.30.0.0/24","ipv6_cidr":"fd00:30::/64"}'

curl -sS -X POST http://127.0.0.1:8080/api/nat44-vnfs \
  -H 'Content-Type: application/json' \
  -d '{"name":"nat44","network_id":2,"enabled":true,"gateway":"10.30.0.1/24",
       "outside_interface":"eth1","outside_address":"198.51.100.10/24",
       "outside_gateway":"198.51.100.1"}'
```

For a VPP DHCP client outside address, omit `outside_address` and
`outside_gateway`. Use `nat44_pool` only when the ISP routes a separate NAT pool
to the host. `GET /api/host/interfaces` reports which NIC carries the default
route and whether a matching `host-<nic>` interface currently exists in VPP;
that default-route NIC and wireless interfaces are rejected by the server. Use
a spare wired Ethernet NIC for the outside uplink.

Create a BGP VNF with one peer. The password is only valid on the `tap`
transport (the memif runtime rejects TCP MD5) and is never returned:

```bash
curl -sS -X POST http://127.0.0.1:8080/api/bgp-vnfs \
  -H 'Content-Type: application/json' \
  -d '{"name":"edge-bgp","network_id":2,"enabled":true,"transport":"tap",
       "local_as":65000,"router_id":"10.30.0.2","peer_as":65001,
       "peer_ip":"10.30.0.254","local_ip":"10.30.0.2/24",
       "peer_gateway":"10.30.0.1","multihop_ttl":64,"passive":false,
       "target_table_id":100002,"next_hop":"10.30.0.2",
       "password":"bgp-secret"}'
```

A DHCPv4 or DHCPv6 VNF can register its active leases in a DNS VNF on the same
network by setting the parent `dns_vnf_id`, `dns_domain`, and `dns_ttl`; the
daemon creates A/AAAA and PTR records for active leases, preferring the client
FQDN and falling back to a MAC/DUID-derived name. Records are removed on
DHCPRELEASE and expiry. Set the DHCP parent `dns` field to the matching `.2`
service address if clients should use it. Deleting a DNS VNF that a DHCP VNF
references returns `409`.

#### VNF child examples

```bash
# DHCPv4 static assignment and DHCP option
curl -sS -X POST http://127.0.0.1:8080/api/dhcp-vnfs/2/static-assignments \
  -H 'Content-Type: application/json' \
  -d '{"mac":"02:00:00:00:00:10","ip":"10.20.0.50"}'

curl -sS -X POST http://127.0.0.1:8080/api/dhcp-vnfs/2/options \
  -H 'Content-Type: application/json' \
  -d '{"code":15,"format":"string","value":"lab.test"}'

# DNS record and forwarder
curl -sS -X POST http://127.0.0.1:8080/api/dns-vnfs/1/records \
  -H 'Content-Type: application/json' \
  -d '{"name":"web.lab.test","type":"A","value":"10.20.0.50","ttl":300}'

curl -sS -X POST http://127.0.0.1:8080/api/dns-vnfs/1/forwarders \
  -H 'Content-Type: application/json' \
  -d '{"address":"1.1.1.1","position":0}'

# NAT44 DNAT rule and BGP advertised prefix
curl -sS -X POST http://127.0.0.1:8080/api/nat44-vnfs/4/dnat-rules \
  -H 'Content-Type: application/json' \
  -d '{"protocol":"tcp","external_port":8080,
       "local_ip":"10.30.0.100","local_port":80}'

curl -sS -X POST http://127.0.0.1:8080/api/bgp-vnfs/5/advertised-prefixes \
  -H 'Content-Type: application/json' \
  -d '{"prefix":"203.0.113.0/24"}'
```

Child creates return `201` with a `Location` header such as
`/api/dns-vnfs/1/records/8`; child deletes return `204`. A child item request
uses the same collection path plus the child ID. Create the parent first,
because every child write requires an existing parent of the matching type.

DHCP options carry a `code`, a `format` (`string`, `ipv4`, `ipv6`, `hex`,
`uint8`, `uint16`, `uint32`, or `domain-list`), and a `value`. For DHCPv6 use
the corresponding DHCPv6 codes, for example option `24` with `domain-list` for
the domain search list. Server-managed structural options such as the subnet
mask, lease timers, and DHCPv6 IA options are rejected. Router and DNS options
(v4 `3`/`6`, v6 `23`) are allowed and override the gateway and `dns` fields
because custom options are applied last. The UI suggests common option codes
and automatically selects the matching format.

#### VNF runtime reads

```bash
curl -sS http://127.0.0.1:8080/api/dhcp-vnfs/2/leases
curl -sS http://127.0.0.1:8080/api/dns-vnfs/1/record-views
curl -sS http://127.0.0.1:8080/api/nat44-vnfs/4/sessions
curl -sS http://127.0.0.1:8080/api/bgp-vnfs/5/status
```

`leases` returns the DHCP leases inside the VNF's configured range. `record-views`
merges configured static records with records derived from DHCP leases; static
records stay visible when the daemon is unreachable and `dynamic_error` reports
the dynamic failure. `sessions` returns the VPP NAT44 translations as strings.
`status` returns the live GoBGP session and RIB snapshot.

```json
{
  "vnf_id": 2,
  "leases": [
    {"client_id": "02:00:00:00:00:10", "address": "10.20.0.50",
     "hostname": "laptop.lab.test", "expires_at": "2026-11-27T06:00:00Z",
     "active": true}
  ]
}
```

```json
{
  "vnf_id": 1,
  "records": [
    {"name": "web.lab.test", "type": "A", "value": "10.20.0.50",
     "ttl": 300, "source": "static"},
    {"name": "laptop.lab.test", "type": "A", "value": "10.20.0.50",
     "ttl": 300, "source": "dhcp", "source_vnf_id": 2}
  ],
  "dynamic_error": ""
}
```

```json
{
  "vnf_id": 4,
  "sessions": []
}
```

```json
{
  "vnf_id": 5,
  "running": true,
  "established": true,
  "session_state": "Established",
  "peer_address": "10.30.0.254",
  "peer_as": 65001,
  "local_as": 65000,
  "advertised": ["203.0.113.0/24"],
  "received": [
    {"prefix": "198.51.100.0/24", "next_hop": "10.30.0.254", "as_path": [65001]}
  ]
}
```

#### VNF reload and restart

Child writes reload the running runtime in place; parent writes restart it:

- A child create, update, or delete writes the child row, bumps the parent
  `updated_at`, and reloads the enabled parent's runtime. The process, listener,
  lease file, and desired spec stay in place: the DHCP handler is swapped, the
  DNS resolver keeps its listener, and BGP withdraws and re-advertises the path
  set. A NAT44 DNAT write replaces the VNF's VPP static mappings while NAT44 and
  the BVI stay up.
- A child write on a disabled parent only stores the row; the next enable loads
  every child row and starts once. A child write on an enabled parent whose
  runtime is stopped or unreachable also stores the row and leaves the VNF
  `degraded` instead of failing. A reachable daemon receives the new spec for
  its next start; if it was unreachable, the reconciler retries the reload once
  it returns (or re-ensures the VNF when the daemon lost the desired spec), so
  the row is served without a manual restart.
- A parent `PUT` that changes any field (name, scalar configuration, transport,
  tap/memif metadata, or `enabled`) stops and starts the enabled runtime. If the
  store write then fails (for example a duplicate name returns `409`), the
  previous runtime is re-activated. Use the type's `.../restart` route for
  manual recovery; it stops and starts the runtime without dropping its leases.
- If a child reload fails, the server restores the previous child row, reloads
  the previous configuration, and returns `500`. If that restore reload also
  fails, the parent is disabled and the response names both failures.
- Enabled VNFs are reconciled automatically when the API starts. A VNF's type
  and network are immutable; delete and recreate it to move it.

#### VNF errors

| Status | Cause |
| --- | --- |
| `201` | Parent or child created; the `Location` header names the new resource. |
| `204` | Parent or child deleted. |
| `400` | Invalid scalar field, range, DNS record, option, DNAT rule, prefix, or a `dns_vnf_id` that is not a DNS VNF on the same network. |
| `404` | Unknown parent or child ID, an ID owned by another VNF type, or the retired `/api/vnfs` path. |
| `409` | Duplicate VNF name, a second VNF of a type on one network, a duplicate child natural key (MAC/IP, option code, record tuple, forwarder address, protocol plus external port, or prefix), or deleting a DNS VNF that a DHCP VNF references. |
| `500` | A runtime reload, NAT44 mapping update, or restore failed; the message names the failure. |
| `503` | A write that must start or restart a runtime found VNF writes unavailable (the VNF runtime is not configured or VPP prerequisites are blocked). |

DHCP and DNS runtimes are hosted by the separate `vnfs` daemon. A shared DHCPv4
stack binds UDP/67 on the network service address `.2`; a dedicated memif stack
binds UDP/67 on its own per-VNF address; a `tap` transport binds UDP/67 or
UDP/547 on the per-VNF tap. NAT44 runs through VPP and requires `vppctl` access.
The API writes inventory and provisions VPP resources, while enabled VNFs
report `degraded` until the daemon is reachable. The daemon needs root or
`CAP_NET_ADMIN` + `CAP_NET_BIND_SERVICE` + `CAP_NET_RAW` for tap VNFs;
activation failures roll back newly created tap/memif resources and leave the
VNF disabled.

While prerequisites are not ready, creation returns a JSON error explaining
which check failed. `GET /api/status` exposes the same information:

```json
{
  "ready": false,
  "thin_pool": {
    "ready": false,
    "state": "missing",
    "detail": "thin pool vg0/rookery does not exist; ...",
    "vg": "vg0",
    "name": "rookery"
  },
  "vpp": {
    "ready": true,
    "state": "ready",
    "detail": "control ping succeeded",
    "socket": "/run/vpp/api.sock"
  }
}
```

VM fields:

VM IDs are UUIDs. Migration `0004_vm_uuid.sql` converts existing integer VM IDs
to UUIDs; disk and media IDs remain integers.

| Field         | Required | Default   | Notes                                      |
| ------------- | -------- | --------- | ------------------------------------------ |
| `id`          | read-only | -        | UUID generated on creation                 |
| `name`        | yes      | -         | Unique, case-insensitive, max 64 chars     |
| `disk_ids`    | yes (create) / no (edit) | - | IDs of existing unattached disks; at least one. On edit, replaces the attached set while the VM is stopped. `disk_id` is still accepted as a single-disk alias on create |
| `disks`       | read-only | -         | Attached disk summaries, in attachment order, including each disk's `serial` |
| `disk_serials` | no (create/edit) | - | Map of disk ID to guest-visible virtio-blk serial; max 20 bytes and unique per VM |
| `interface_ids` | no (create/edit) | `[]`  | IDs of unattached virtual interfaces to attach at creation, or the desired set on update with `replace_interface_ids` |
| `replace_interface_ids` | no (edit) | `false` | Explicitly replace the interface set; allows clearing all interfaces |
| `replace_disk_ids` | no (edit) | `false` | Explicitly replace the disk set; empty is rejected because a VM needs a disk |
| `boot_media_id` | no     | -         | ID of an installation media entry; omit to boot from disk |
| `console_enabled` | no   | `false`   | Allow the VNC console for this VM          |
| `description` | no       | `""`      | Max 2000 chars                             |
| `status`      | no       | `stopped` | See statuses below                         |
| `vcpus`       | no       | `1`       | 1–128                                      |
| `memory_mb`   | no       | `512`     | 128–1048576                                |

`disk_serials` maps disk IDs to guest-visible virtio-blk serials. A serial is
limited to 20 bytes, may contain only letters, digits, `.`, `_`, `:`, and `-`,
and must be unique within the VM. Send it with `disk_ids` on create;
on update, send it with the replacement `disk_ids`, or by itself to update the
serials for the current attachment order. The map is the complete serial set;
attachments without an entry have no serial. Omitting the map while replacing
disks clears the replaced serials. Guests can read the serial from
`/sys/block/vdX/serial` (and udev's `ID_SERIAL`), which lets them identify a
disk's role without relying on device order.

New VMs have console access disabled by default. Existing VMs are enabled by
migration `0005_console_access.sql` so upgrades do not cut off active consoles.
Toggle `console_enabled` with `PUT /api/vms/{id}`. When disabled, the VNC
WebSocket returns `403` and any already-open console is closed within about a
second.

Disk fields: `name` (required, unique, max 127 chars), `size_gb` (default `10`,
1–65536), `storage_backend_id`, `template_disk_id`, `is_template`, and
`host_device`. Disk size is provisioned as a thin-LVM virtual size in GB unless
`host_device` registers an existing host block device; that device's exact size
is returned as `size_bytes` and `source` is `host-device`. Templates are
backend-scoped, cannot be attached to a VM, and can be marked or unmarked with
`PUT /api/disks/{id}`. Deleting a template with clones is blocked unless the
backend sets `allow_template_delete_with_clones`.

Template-capable backends add `supports_templates`, `preparation_script`, and
`preparation_timeout` to their config. The script runs as the API user, receives
disk details in the `ROOKERY_DISK_JSON` environment variable, and is responsible
for creating the clone LV/device. Its JSON contains `operation` (`create` or
`delete`), `request_id`, `disk`, optional `template`, and `backend` objects. On
failure the script output is logged and the operation is rolled back; clones
created by a script are removed by the script on deletion.

`scripts/lvm-thin-snapshot-disk.sh` implements this contract for LVM thin
backends. It reads `ROOKERY_DISK_JSON`, creates a thin snapshot of the template,
clears the thin-snapshot activation-skip flag, activates the clone, and
optionally extends it to the requested `disk.size_gb`. On `delete` it removes
the clone; it also refuses to remove an unrelated pre-existing LV during
create-failure cleanup. Set the backend's `preparation_script` to the script's
absolute path. See [`scripts/README.md`](../scripts/README.md) for requirements and standalone CLI
usage.

Template disks also accept `provisioning_script` and `provisioning_timeout`
(default `5m`). After the backend preparation script creates a clone, Rookery
runs this script as the API user with `ROOKERY_PROVISION_JSON` containing
`operation` (`provision`), `request_id`, `disk`, `template`, `backend`, and the
caller's arbitrary `properties` object. `POST /api/disks` accepts
`provisioning` as a JSON object when `template_disk_id` is set. The reference
script supports `properties.resize_disk = true` to extend a supported root
partition (including a DOS root-plus-swap layout, with the swap recreated using
its original UUID/label) and grow the filesystem. Other layouts are resized
only within their current partition. Provisioning is skipped when that object
is omitted or empty. If provisioning fails or times
out, clone creation is rolled back and the preparation script's `delete`
operation runs. `PUT /api/disks/{id}` can set or clear a template's
`provisioning_script`/`provisioning_timeout`.

See [`scripts/template-provision.sh`](../scripts/template-provision.sh) for a
reference script that mounts the clone (including partitioned LVM images),
changes the hostname, timezone, and SSH authorized keys, logs each stage, and
always attempts to unmount the clone. Scripts run with the API user's
privileges and should only contain trusted commands. See
[`scripts/README.md`](../scripts/README.md) for setup details.

Media fields: `name` (required, unique, max 127 chars) and `path` (required,
absolute path to an existing regular file). `size_bytes` is read from the file
and cannot be set by clients. Media entries are read-only: the API never copies
or modifies the file. `DELETE /api/media/{id}` removes only the inventory entry
and is rejected while a VM uses the media as boot media.

LightVM kernels use `name`, `description`, `path`, and `file_name`.
`size_bytes` and `managed` are derived by the server; `managed` is true when
the path is inside `-lightvm-dir`. Uploads use the native
`POST /api/lightvm/uploads` multipart endpoint, which accepts `kind=kernel` or
`kind=initramfs` and a `file` part and returns
`{path, file_name, size_bytes}`. Create kernel records with
`POST /api/lightvm/kernels` and initramfs records with
`POST /api/lightvm/initramfs`, then apply labels to entity type
`lightvm_kernel` or `lightvm_initramfs`. Deleting an uploaded image removes its
managed file; `PUT` can point the record at a replacement file and removes the
previous managed file after the update succeeds. The native multipart upload
endpoint is available on the local HTTP listener only. The public gRPC
listeners expose `LightVMArtifactService.UploadArtifact`, a client-streaming
RPC that accepts `{kind, file_name, chunk}` messages and stores the file in
managed LightVM storage, plus `DeleteArtifact` for cleanup. The Terraform
provider uses this RPC for `source_path` uploads.

LightVM records are created at `POST /api/lightvm/instances` with `name`,
`description`, `vcpus`, `memory_mb`, `console_enabled`, `ephemeral`,
`cgroup_class`, `kernel_id`, `initramfs_id`, `image` (optional when a disk is
attached), `env` (`name`/`value` pairs),
`config_files` (ordered `{name, content}` entries for the rookery-config tar),
either `executable_path` plus `executable_args` (ordered strings) or
`executable_script` (inline script content, max 1 MiB), `append`, `disk_ids`
(ordered), `disk_serials` (map of disk ID to virtio-blk serial),
`virtiofs_shares`, `interface_ids`, and `consoles` (an ordered list
of `name` entries). `executable_path` and `executable_script` are mutually
exclusive; `executable_args` cannot be combined with `executable_script`. Every
LightVM has at least one console (up to 32); omitting `consoles` creates a
single console named `console`. The server assigns each console an ID and
guest port name: the first console is `org.example.console`, additional
consoles are `org.example.console.<N>`. `append` is the kernel command line and defaults to
`console=hvc0 rdinit=/init` when omitted on create; on update it is stored
exactly as sent (empty clears it). `PUT` replaces every editable field,
including the full console, interface, `disk_ids`, `disk_serials`,
`config_files`, and `virtiofs_shares` sets; set `replace_disk_ids` with an empty
list to clear disks explicitly. `disk_serials` follows the same rules as VM disks: at most 20
bytes, characters from `[A-Za-z0-9._:-]`, and unique per LightVM. On update,
send it with a replacement `disk_ids` set or by itself to update the current
attachments; it is the complete serial set, and attachments without an entry
have no serial. Omitting it while replacing disks clears the old serials.

`image` is optional when at least one disk is attached. A LightVM with no
container image is disk-backed; the first attached disk is the boot disk.
Rookery skips buildah, the container rootfs,
`.env`/`.entrypoint`, and the `rootfs` virtiofs device, then boots the kernel and
initramfs with the attached disks. A disk-backed definition may still set `env`,
`config_files`, `executable_path` plus `executable_args`, or
`executable_script`. Rather than
modifying the disk image, Rookery writes an attempt-scoped, read-only,
uncompressed tar archive (`<run-dir>/lightvm-<uuid>-<token>.rookery-config.tar`,
mode 0600) and attaches it after the workload disks as a read-only virtio-blk
device with serial `rookery-config`. The archive contains `env` (one
`NAME=value` per line) and/or `startup-cmd` (an executable `#!/bin/sh` script)
when those fields are set, followed by every `config_files` entry at its
configured relative path. `config_files` is only valid for disk-backed
definitions; each name must be relative, unique, free of `.`/`..` components,
and must not use the reserved root names `env` or `startup-cmd`. Content is
text (UTF-8). At most 64 files are allowed, each at most 1 MiB, with a combined
content limit of 4 MiB.
The guest can find the device through
`/dev/disk/by-id/virtio-rookery-config` when udev is available, or by scanning
`/sys/block/*/serial` for `rookery-config`, and can read it with, for example,
`tar -xOf /dev/disk/by-id/virtio-rookery-config env` or
`tar -xf /dev/disk/by-id/virtio-rookery-config -C /run/rookery`. Rookery does
not execute `startup-cmd` itself; the bundled
`initramfs-lightvm-disk-rootfs` and `initramfs-lightvm-overlay-rootfs` extract
the archive into `/run/rookery`, export `env`, and exec `startup-cmd` as PID 1
unless an explicit `init=`/`lightvm.init=` is set. A custom initramfs may
consume the device differently. When a config drive is attached, Rookery uses
explicit `virtio-blk-pci` devices for the workload disks as well, so the config
device follows them and `vda`, `vdb`, ... keep their existing order. Set `append` as needed for the disk (for example
`root=/dev/vda1 rootwait`); Rookery does not add `root=`. The repository's `initramfs-lightvm-disk-rootfs` artifact is a
generic initramfs for this mode: it finds a virtio-fs tag `root`/`rootfs`, the
`root=` device, or a virtio-blk disk with serial `root`/`rootfs`, mounts the
filesystem, and runs `init=` (or `/init`, `/sbin/init`, `/bin/init`). Pair it
with the storage or k8s kernel variant for ext4/XFS roots. For a writable overlay
root, use `initramfs-lightvm-overlay-rootfs` with `overlay-rootfs=true`; disks
with serials `overlay=<N>`, `overlay:<N>`, or `overlay-<N>` become layers, the
highest N is the writable upper, and the upper is mounted with
`index=off,metacopy=off,redirect_dir=nofollow,uuid=null`. A LightVM must have either
an image or at least one disk. Buildah is
required only for image-backed LightVMs; virtiofsd is required only for
image-backed LightVMs or host-directory shares.

The ID is a
UUID. Kernel and initramfs references are required and cannot be deleted while
a LightVM uses them. Disks and interfaces attached to a VM or another LightVM
are rejected, as are templates and disks in a deletion state. Each
`virtiofs_shares` entry is `{host_path, tag, read_only}`: `host_path` must be an
absolute existing host directory, `tag` must be unique and match
`[A-Za-z0-9][A-Za-z0-9._-]*` (the tag `rootfs` is reserved), and `read_only`
defaults to true. A LightVM may have at most 24 combined disks, interfaces, and
host-directory shares for a new or growing definition; the kernel image remains
mandatory. Creating a LightVM stores the definition and starts it immediately,
like VM creation; stopping it is always an explicit action. If the start fails,
the definition is removed again, together with any partial runtime, so a failed
create leaves no LightVM behind. An explicit `POST .../start` starts a stopped
definition. Starting uses buildah to pull `image` if missing,
creates an attempt-named ephemeral writable container, mounts its rootfs,
writes the environment variables to `<rootfs>/.env` as one `NAME=value` line
each and an executable `<rootfs>/.entrypoint` script. In path mode the script
contains the executable path and args; in script mode the configured content is
written verbatim, with `#!/bin/sh` added only when it does not already start
with a shebang. Rookery then starts `virtiofsd` and launches QEMU with `-kernel`, `-initrd`,
`-append`, one virtio drive per disk in attachment order, an optional
read-only `rookery-config` config drive for disk-backed definitions with env or
startup data, a `vhost-user-fs-pci` device tagged `rootfs`, one additional
virtiofs device per host-directory share, one virtio console socket per
configured console under the QEMU run directory, the cgroup class, and any
vhost-user interfaces. The container-root initramfs mounts the `rootfs` tag and
execs `/rootfs/.entrypoint` as PID 1, so its exit ends the guest; Rookery does
not change `append`.
`POST .../stop` terminates QEMU, stops virtiofsd, unmounts/removes the buildah
container, and deleting a running LightVM stops it first. Guest writes live in
the ephemeral container overlay and are discarded on stop.

Set `ephemeral` to make a LightVM one-shot. Rookery boots it normally, but when
the guest kernel exits the runtime is terminated automatically: QEMU is stopped
and its console/monitor/QMP sockets are removed, virtiofsd processes are
stopped, and the attempt container and config drive are deleted. Rookery then
deletes the LightVM definition. Deleting the definition cascades its
`workload_disks` and `lightvm_interfaces` rows, so attached disks and network
interfaces become available to other VMs and LightVMs; the disk records, data,
network records, and VPP interfaces themselves are not deleted. An explicit
`POST .../stop` on an ephemeral LightVM behaves the same way: it tears down the
runtime, deletes the definition, and releases the attachments.
An ephemeral start adds `-no-reboot` to QEMU and appends `panic=-1` to the
kernel command line unless the caller already supplied a `panic=` value. A
guest reboot, a kernel panic, or a poweroff therefore makes QEMU exit (a plain
CPU halt without an ACPI poweroff is indistinguishable from an idle guest and
does not by itself end the run). The API reaps the exited process within about
a second. Ephemeral LightVMs are not auto-started after an API or host restart;
a run that is still alive keeps running, while a finished run is deleted. If
cleanup or deletion fails, the definition stays `terminated` so the reaper can
retry; it is never started again. `ephemeral` is editable while the LightVM is
stopped.

Responses include
`disk_ids`/`disks` in attachment order (each disk includes its `serial`),
`virtiofs_shares` with resolved positions, and `run_state` for a live QEMU
(`running`, `paused`, or `paused (io-error)`). While running, the response also
includes `console_socket` for the first console and a `consoles` list with each
console's `id`, `name`, `port_name`, and host `socket`. No graphical
display or VNC device is created. The native
`/ws/lightvms/{id}/console?console=<id>` WebSocket proxies the selected console
socket and requires `console_enabled`; without `console`, the first console is
used. The UI opens it from the **Console** action using
`/lightvm-console.html?vm=<uuid>` and lets the user choose a console on that
page. The environment, executable path, script, and argument fields are not passed
over the kernel command line; the initramfs has its own workload contract.
For disk-backed definitions they are passed only through the `rookery-config`
block device.
`virtiofsd` is resolved next to the `rookery` binary unless configured with
`-virtiofsd-bin`. `/api/status` includes a
`lightvm` component reporting buildah/virtiofsd availability; the LightVM tab
shows its error and disables Start only for definitions that need a missing tool.

### Direct LightVM console access

`POST /api/lightvm/instances/{id}/console-access` issues a time-limited bearer
token for a LightVM console so scripts and other non-browser clients can connect
directly to the console WebSocket instead of going through the UI:

```bash
curl -sS -X POST \
  https://rookery.example:8443/api/lightvm/instances/<uuid>/console-access \
  --cert client.crt --key client.key --cacert ca.crt \
  -H 'Content-Type: application/json' \
  -d '{"ttl_seconds": 3600}' | jq .
```

The request accepts `console_id` (optional; `0` or omitted selects the first
console) and `ttl_seconds` (required, 1–86400). The response contains the
one-time `token`, the absolute `websocket_path`, a ready-to-use `websocket_url`
when the request arrived through the HTTP gateway, the resolved `console_id` and
`console_name`, and `expires_at`. Only a SHA-256 hash of the token is stored, so
the token cannot be retrieved after the response.

Connect with any WebSocket client using the returned URL. The local listener
uses `ws://127.0.0.1:8080`; the public mTLS listener uses `wss://<host>:8443`
and also requires the client certificate, so configure that certificate in the
WebSocket client:

```bash
WS_URL=$(curl -sS ... | jq -r .websocket_url)
websocat "$WS_URL"
```

The token can be reused until it expires and is scoped to the issued console.
The server still requires `console_enabled` and a running LightVM when the
WebSocket connects. Open sessions close when console access is disabled, the
LightVM stops, or the token expires. Updating or deleting the LightVM
invalidates outstanding tokens. Treat the token as a secret bearer credential:
use `wss` or the local listener, and do not put it in shared logs.

Valid statuses are `stopped`, `starting`, `running`, `stopping`, `paused`, and
`error`; an ephemeral LightVM may briefly report `terminated` if its runtime
cleanup or deletion is still being retried. A VM can have multiple disks. At creation, provide `disk_ids` with at
least one existing unattached disk; the first ID is the boot disk. To replace
the attached set, send `disk_ids` on `PUT` while the VM is stopped; omit it to
leave the disks unchanged. A read-write disk can be attached to only one VM; a
read-only disk may be shared. A disk cannot be deleted while attached. Deleting
a VM makes all of its disks available again.
Deleting a disk removes both its LVM thin volume and its inventory record. The
VM response includes `disk_ids` and a `disks` array with disk details.
Unlike disks, a VM's boot media can be changed or cleared by `PUT`; sending
`boot_media_id` selects media and omitting it clears the selection.
Error responses use `{"error":"..."}` with a suitable HTTP status.

The UI is a thin client over these endpoints, so it can be replaced by any other
API consumer. Disk, media, QEMU lifecycle, and VPP network management are wired
up. Guest networking uses VPP vhost-user interfaces attached through Rookery
Networks; `-nic none` only disables QEMU's default NIC.
