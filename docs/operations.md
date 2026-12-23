# Operations

This document covers host prerequisites, first-time initialization, running
the API and VNF daemon, configuration, logging, and VM lifecycle. See
[Networking](networking.md) for VPP/VNF details and [API](api.md) for the
public API.

## Install

Prebuilt static binaries for Linux x86_64/amd64 are published on the
[releases page](https://github.com/voidstarit/rookery/releases). The release
archive contains `rookery`, `vnfs`,
`terraform-provider-rookery_<version>_linux_amd64`, `config.example.yaml`, the
`docs/` documentation set, and the LVM snapshot helper script. The Terraform provider is also published as a standalone
release asset.

For a source build, see [Development](development.md).

## Running the API

A small management server tracks VM, disk, and installation-media inventory in
SQLite. It uses the Go standard library HTTP server and the pure-Go
`modernc.org/sqlite` driver, so no CGO or external database is required. The web
UI, favicon, and SQL migrations are embedded into the binary with `go:embed`.
Creating a disk provisions a blank thin-LVM volume in a registered storage backend;
VM creation attaches one or more of those pre-created disks and optionally a read-only
ISO as boot media, then starts the VM; stopping it is always an explicit action. VMs run under QEMU with KVM acceleration, and the UI opens an
embedded noVNC client through a server-side WebSocket-to-Unix-socket proxy.
Rookery Networks are VPP bridge domains; vhost-user interfaces created on a
network can be attached to VMs and become virtio-net devices when the VM starts.
An optional NAT44 VNF can give a dedicated network an IPv4 gateway and an
outside uplink.

The server has three commands:

- `init` — idempotently create the LVM thin pool and verify the FD.io VPP API.
- `serve` — run the gateway API and UI. It starts even when prerequisites are
  missing and reports readiness. The bootstrapped default storage backend needs its thin
  pool; additional storage backends are validated when used. VM creation needs
  the thin pool and VPP, and starts the VM, so QEMU/KVM must be available too. Installation media only registers existing files and
  has no host prerequisites.
- `create-client-cert <name>` — issue an mTLS client certificate using the
  server's CA and database. It writes the client certificate, private key, and
  CA certificate to the selected output directory. The alias
  `issue-client-cert` is also accepted.

The API intentionally has **no authentication or authorization**, including the
VNC console proxy. Run it on a trusted network or behind a reverse proxy that
adds access control; otherwise anyone who can reach the HTTP port can control
running VMs.

## Host prerequisites

- Go 1.26 or newer (build only)
- LVM2 tools (`vgs`, `lvs`, `lvcreate`) and an existing volume group
- FD.io VPP with its binary API enabled (`socksvr`), normally `/run/vpp/api.sock`
- The VPP vhost-user plugin (`vpp-plugin-core`) installed and loaded; check with
  `vppctl show plugins | grep vhost`
- The VPP ACL plugin loaded for interface ACLs; check with
  `vppctl show plugins | grep acl`
- No external DHCP or DNS daemon is required; DHCPv4/DHCPv6 use the embedded
  CoreDHCP servers and DNS VNFs run the built-in resolver
- A spare **wired** Ethernet NIC for NAT44 outside use; wireless and the host
  default-route NIC are rejected
- `vppctl` on `PATH` with access to VPP's CLI socket for NAT44 VNFs
- `ethtool` for disabling RX GRO/LRO on AF_PACKET host NICs; Rookery logs a
  warning and continues without it, but NAT44 download performance can suffer
- Root or `CAP_NET_ADMIN` + `CAP_NET_BIND_SERVICE` + `CAP_NET_RAW` for VNF tap setup,
  UDP 67/547 binding, and NAT44 host-NIC takeover
- `iproute2` (`ip`) for assigning IPv4/IPv6 gateway addresses to VNF taps and
  flushing an outside NIC before VPP takes it over
- QEMU with KVM support (`qemu-system-x86_64` and `/dev/kvm`), including
  `vhost-user-fs-pci` for LightVM image sharing
- `buildah` for LightVM image pull/mount, with access to its container storage
- `virtiofsd` next to the `rookery` binary (or set `-virtiofsd-bin` /
  `ROOKERY_VIRTIOFSD_BIN`); the LightVM tab reports a runtime-unavailable error
  and disables Start if either tool is missing. Run `make virtiofsd` to download
  it into `extra/virtiofsd/`; release archives include it next to `rookery`.
- Permission to create `/run/rookery` (or configure another `-run-dir`) and to
  start QEMU processes
- cgroup v2 mounted at `/sys/fs/cgroup` and write access below `-cgroup-root`
  (default `/sys/fs/cgroup/rookery-cgroup`) to enable host and class resource limits;
  Rookery reports cgroup availability in Settings and refuses to start a VM
  when enabled limits cannot be applied

The socket is VPP's **binary API** socket, not the CLI socket
(`/run/vpp/cli.sock`) or a QEMU vhost-user socket. The default is
`/run/vpp/api.sock`.

Build standalone binaries:

```bash
go build -o bin/rookery ./cmd/rookery
go build -o bin/vnfs ./cmd/vnfs
```

## Initialize

`init` is safe to run repeatedly. It verifies the volume group, creates the thin
pool only if it does not exist, and then checks that the VPP API socket exists
and answers a GoVPP `control_ping`.

```bash
sudo ./bin/rookery init \
  -vg vg0 \
  -thin-pool rookery \
  -size 100%FREE \
  -vpp-socket /run/vpp/api.sock
```

- An existing thin pool is left untouched (it is not resized).
- `-size` defaults to `100%FREE` and accepts normal LVM size syntax.
- `-thin-pool vg0/rookery` can be used instead of passing `-vg` separately.
- `init` fails if VPP is not reachable or the socket is not a Unix socket.

Run as root or as a user with permission to create logical volumes.

## Serve

```bash
./bin/rookery serve \
  -vg vg0 \
  -thin-pool rookery \
  -vpp-socket /run/vpp/api.sock
```

Open <http://127.0.0.1:8080>. No flags are required to start the server: if the
thin pool or VPP are unavailable, the UI shows the reason and the readiness
state. The server rechecks every 10 seconds. Run the server as root or as a user
with permission to run `lvcreate`/`lvremove`, start QEMU, access `/dev/kvm`, and
access the VPP socket; disk creation and deletion operate on the host.


## Start the VNF daemon

The API and VNF daemon are separate processes. For normal operation start `vnfs`
before or alongside the API; the API starts even when the daemon is unavailable
and reports enabled VNFs as `degraded` until it connects. The 0061 upgrade below
is the exception: start the upgraded API before the upgraded daemon.

```sh
sudo vnfs -config /etc/rookery/config.yaml
```

The daemon owns the CoreDHCP, DNS, gVisor memif, and GoBGP runtimes and restores
its persisted desired VNFs after a restart. Its control surface is four typed
internal services (`DHCPDaemon`, `DNSDaemon`, `BGPDaemon`, and
`VNFRuntimeAdmin`), not one shared VNF call. The API owns SQLite and all VPP
provisioning (memifs, taps, BVIs, NAT44) and controls the daemon over the
internal gRPC socket configured by `api.vnf_addr` / `vnf.listen`.

The VNF schema changed in migration `0061_per_type_vnfs.sql`. Upgrading from a
database that still has `vnfs.config` is a hard cut; follow
[Upgrade to per-type VNF storage](#upgrade-to-per-type-vnf-storage) rather than
restarting the binaries in place.

## Upgrade to per-type VNF storage

Migration `0061_per_type_vnfs.sql` replaces the shared `vnfs.config` JSON column
with typed parent and child tables. Old and new binaries cannot share a
database, so upgrade the API, daemon, UI, and Terraform provider as one release.

1. Stop the API and then the VNF daemon. Do not run a new binary against the old
   schema or an old binary against the new schema.
2. Back up SQLite while both processes are stopped. With the CLI:
   `sqlite3 /var/lib/rookery/rookery.db ".backup '/var/lib/rookery/rookery-pre-0061.db'"`
   (use your database path). Copy the backup off the host.
3. Upgrade `rookery`, `vnfs`, the embedded UI (shipped in the API binary), and
   `terraform-provider-rookery` together. There is no compatibility window.
4. Start the API first. `store.Open` runs a read-only preflight and then applies
   migration 0061 in one transaction. If the preflight fails, the API exits
   without migrating and reports the VNF IDs and fields to fix.
5. Start the daemon. The API's startup reconciliation re-sends every enabled VNF
   through the typed ensure calls. Old daemon `VNFSpec` state files are ignored;
   the daemon writes `DesiredRuntime` wrappers as the API re-sends the specs.
6. Verify the four typed lists (`/api/dhcp-vnfs`, `/api/dns-vnfs`,
   `/api/nat44-vnfs`, `/api/bgp-vnfs`), confirm `/api/vnfs` returns `404`, and
   check that enabled VNFs are `running` rather than `degraded`. If the API
   finished its first reconciliation before the daemon was reachable, restart
   the affected VNF (or the API) to re-send its typed spec.
7. Move Terraform state with `terraform state rm` and `terraform import`; see
   the [Terraform notes](agent-notes/terraform.md#state-migration).

### Preflight failure

A preflight error names each offending VNF and field and leaves
`PRAGMA user_version` at 60, so the API does not start with a partial schema.
Fix the named rows in the stopped schema-60 database (for example remove a
duplicate static-assignment MAC or a `dns_vnf_id` that points at another
network), then start the API again. Restoring the pre-upgrade backup is also
safe. A message saying the database reports version 61 but still has
`vnfs.config` and no typed tables means the file carries a pre-release 0061
stamp: restore the backup rather than retrying.

### Rollback

Stop the API and the daemon, restore the pre-upgrade SQLite backup, reinstall
the previous `rookery` and `vnfs` binaries (and the matching provider), then
start the API followed by the daemon. The old schema has no typed tables, so
records created after the backup are lost; restoring only the binaries without
the backup leaves a database the old server cannot read. Refresh the UI after
the rollback so it stops calling the typed endpoints.

## Logging

Both binaries log through `zerolog`. `-log-level` (`trace`, `debug`, `info`,
`warn`, `error`; default `info`) and `-log-format` (`console` or `json`;
default `console`, with colors only on a terminal) control the output and can
also be set with `ROOKERY_LOG_LEVEL` and `ROOKERY_LOG_FORMAT`. Every line is
tagged `service=rookery` or `service=vnfs`, and structured fields such as
`vnf_id`, `network`, `method`, `path`, `status`, and `duration` stay typed
integers, strings, and durations instead of being pre-formatted. Use
`-log-format json` when shipping logs to journald, Loki, or ELK. At
`-log-level trace`, the VNF daemon logs every control RPC (method, duration,
status), client connection changes, supervision decisions, DHCPv4/DHCPv6
request/reply details, DNS queries/records/forwarding results, and BGP
advertised/installed/withdrawn routes. DHCP lease allocation and release are
logged at `info`; renewals at `debug`.

## UI and inventory

The UI has **Virtual machines**, **Disks**, **Installation media**,
**Rookery Networks**, **VNFs**, and **LightVM** tabs. The **Disks** tab manages storage
backends, creates LVM thin disks, and registers host block devices for
passthrough. The create dialog's **Storage source** selector switches between an
LVM thin volume and a host disk, partition, logical volume, RAID array, or
loop/ram/zram device discovered through
`/api/host/block-devices/attachable`; unavailable devices are disabled with the
reason the host is using them. VM creation requires VPP and at least one
unattached disk, and requires a ready thin pool only when an LVM disk is
selected. The VM form uses a dropdown-and-Add picker for disks; the first added
disk is the boot disk, and disks can be added or removed while the VM is
stopped. The disk picker includes an optional serial field for each attached
disk; API clients set the same values with the `disk_serials` map. Serials are
limited to 20 bytes from `[A-Za-z0-9._:-]` and must be unique within the
workload. Guests can use `/sys/block/vdX/serial` or udev's `ID_SERIAL` to
identify a disk's role regardless of attachment order.
The `default` backend is bootstrapped from
the API `-vg`/`-thin-pool` flags when supplied; otherwise `serve` starts with
the first registered storage backend, and adding a backend in the UI updates
readiness. LVM thin-pool backends can be registered and selected from the UI. Kouja
backends are registered with the driver `kouja`, an endpoint, storage class,
iSCSI initiator IQN, and PEM-encoded CA, client certificate, and client key
content. The UI accepts pasted PEM or files loaded in the browser and stores the
content with the backend; protect the SQLite database and backups accordingly.
Legacy `ca_file`/`client_cert_file`/`client_key_file` paths remain accepted for
existing backends. Kouja's session observation is refreshed on its reconcile interval, so a stale
`SESSION_ACTIVE` is ignored; only a fresh non-zero active-session count blocks a
start. If that happens, Rookery waits briefly and rechecks, and the UI retries
the start automatically after the previous QEMU session drains. The client certificate must contain exactly one
`spiffe://kouja/caller/<name>` URI SAN; keep that identity stable across
certificate rotation. Kouja disks are exported directly to QEMU;
the host does not create an `iscsiadm` session. Queue a kouja disk delete and
let the reclaimer finish it; `delete_failed` rows can be retried. If cleanup is
stuck, select **Force remove** in the Disks tab (or call
`DELETE /api/disks/{id}?force=true`) to drop the inventory record while cleanup
is still pending or has failed; the remote volume may remain and must be removed
on the storage backend. Disk
throughput and IOPS limits are configured through reusable throttling classes
in the Disks UI, and QEMU applies them at the next VM start. A class edit does
not modify a running QEMU process. Deleting a class is blocked while disks use
it. Templates cannot carry a class; converting a disk to a template clears it.
The class feature is tested with QEMU 10.0.13, and earlier versions are not
verified.

Migration `0051_disk_throttle_classes.sql` adds the class inventory and disk
reference; `0052_drop_disk_bandwidth.sql` removes the obsolete raw bandwidth
columns later in the same release. Migration `0053_workload_disks.sql` replaces
`vm_disks` with the shared VM/LightVM `workload_disks` owner table and makes
`vms.disk_id` inert. Before upgrading, take a pre-upgrade database backup and
inspect legacy pointers that cannot be backfilled:

```sql
SELECT v.id AS vm_id, v.name AS vm_name, v.disk_id, d.name AS disk_name,
       EXISTS (SELECT 1 FROM vm_disks vd WHERE vd.vm_id = v.id) AS has_disks,
       EXISTS (SELECT 1 FROM vm_disks vd2
               WHERE vd2.disk_id = v.disk_id AND vd2.vm_id <> v.id) AS owned_elsewhere
FROM vms v
LEFT JOIN disks d ON d.id = v.disk_id
WHERE v.disk_id IS NOT NULL
  AND (NOT EXISTS (SELECT 1 FROM disks d2 WHERE d2.id = v.disk_id)
       OR EXISTS (SELECT 1 FROM vm_disks vd WHERE vd.vm_id = v.id)
       OR EXISTS (SELECT 1 FROM vm_disks vd2
                  WHERE vd2.disk_id = v.disk_id AND vd2.vm_id <> v.id));
```

Rows with `has_disks`, `owned_elsewhere`, or a missing disk are skipped and
logged; attach a replacement disk to the affected VM after the upgrade. Downgrading to `v0.1.6` is unsupported because the older server
does not know `disk_throttle_classes` and the raw columns are gone; restore the
backup if a rollback is unavoidable.
Each configured LVM backend has an **Import** action that lists existing thin
volumes in its pool and registers selected volumes as disks without modifying
LVM. Already registered volumes are shown as unavailable. The driver and config
are stored separately so future drivers (for example Ceph) can be added without
changing the disk inventory. While blocked, the corresponding create buttons are
disabled (except that host passthrough disks remain selectable when only the
thin pool is missing) and the API returns `503 Service Unavailable`:

- `POST /api/disks` requires a valid selected storage backend for LVM disks;
  the bootstrapped default backend must have a ready thin pool. Host passthrough
  disks bypass LVM and storage-backend readiness.
- `POST /api/vms` requires a ready VPP and an available disk. A ready thin pool
  is required only when at least one attached disk is LVM-backed; a VM using
  only host passthrough disks can start while the thin pool is unavailable.

Media entries are read-only references to existing ISO files on the host. The
server records the absolute path and file size but never copies or modifies the
file, and any number of VMs can use the same media as boot media.

Console access is a per-VM setting. The VM editor has a **Console access**
checkbox; new VMs default to disabled. The VNC WebSocket returns `403` while it
is disabled, and open consoles are closed shortly after an administrator turns
it off. Because the API has no authentication, this flag is not a security
boundary against API access; restrict `PUT /api/vms/*` to administrators behind
an authenticating proxy if end users can reach the API.

The **LightVM** tab provides kernel, initramfs, and LightVM inventory plus
start/stop lifecycle and serial-console access.
Images are uploaded through the local UI/API, streamed into `-lightvm-dir`
(`ROOKERY_LIGHTVM_DIR`, default `/var/lib/rookery/lightvm`), and stored under
`kernels/` or `initramfs/`. Each record has a unique name, an optional
description, labels, and the original file name. Uploads are limited to 1 GiB.
Deleting an uploaded image removes the managed file; records registered with an
existing absolute host path are not allowed to delete that host file.

A LightVM definition includes a name, description, vCPUs, memory, console flag,
cgroup class, kernel and initramfs, an optional container image, environment
variables, ordered user config files (`config_files`), either an executable
path and argument list or inline executable script content, a kernel command
line, ordered block disks, ordered host-directory virtiofs shares, network
interfaces, and an ordered console list.
`executable_path` and `executable_script` are mutually exclusive, and script
mode does not accept executable arguments. Disks support the same LVM-thin, host-passthrough, and
Kouja sources as VMs and use the same ownership rule: a read-write disk belongs
to one VM or one LightVM, never both, while a read-only disk may be attached to
any number of workloads. Host-directory shares bind an absolute existing
directory with a unique guest tag; `read_only` defaults to true, and the tag
`rootfs` is reserved. Read-only enforcement uses virtiofsd `--readonly`
(virtiofsd 1.13+). Up to 24 combined disks, interfaces, and shares are allowed
for a new or growing definition;
existing over-budget definitions can be reduced or renamed but cannot start.
The kernel image remains mandatory and `append` remains caller-owned; Rookery
does not add or rewrite `root=`. `image` may be omitted when at least one disk is
attached: that definition is disk-backed, the first attached disk is the boot
disk, and it boots the kernel/initramfs from the disks without buildah, a
container rootfs, `.env`/`.entrypoint`, or the `rootfs` virtiofs device. A
disk-backed definition may still set environment variables, arbitrary config
files, and a startup command or script. Rookery writes an attempt-scoped,
read-only, uncompressed tar archive to
`<run-dir>/lightvm-<uuid>-<token>.rookery-config.tar` and attaches it after the
workload disks as a read-only virtio-blk device with serial `rookery-config`.
The archive contains `env` (one `NAME=value` per line), `startup-cmd` (an
executable `#!/bin/sh` script) when set, and every user config file at its
relative name. The LightVM form's **Config files** section accepts uploaded
text files or pasted name/content pairs (up to 64 files, each up to 1 MiB and
4 MiB combined); names are relative, must not traverse (`..`), and may not use
the reserved root names `env` or `startup-cmd`. Guests can
find the device through `/dev/disk/by-id/virtio-rookery-config` with udev, or by
scanning `/sys/block/*/serial`, and read it with `tar -xOf` or `tar -xf`.
Rookery does not execute the startup command itself; the bundled
`initramfs-lightvm-disk-rootfs` and `initramfs-lightvm-overlay-rootfs` extract
the archive into `/run/rookery`, load its environment, and exec `startup-cmd`
as PID 1 unless an explicit `init=`/`lightvm.init=` is set. A custom initramfs
may consume the device differently. When a config drive is attached, Rookery
uses explicit `virtio-blk-pci` devices for the workload disks too, preserving
their `vda`/`vdb` order. `append` should describe the disk root (for example
`root=/dev/vda1 rootwait`). A definition
must have either an image or at least one disk. The repository also builds a
generic disk-root initramfs, `initramfs-lightvm-disk-rootfs` (`make -C
extra/linux-kernel initramfs-disk-rootfs`), for an existing Linux root
filesystem. It tries a virtio-fs tag `root` then `rootfs`, then the `root=`
device, then a block device whose virtio-blk serial is `root` or `rootfs`
(whole disk first, then its partitions, Linux filesystems only). `init=` or
`lightvm.init=` selects the init; otherwise `/init`, `/sbin/init`, and
`/bin/init` are tried. `rootfstype=`, `rootflags=`, `ro`, `rw`, `rootdelay=`,
and `rootwait` are honored, and `root=UUID=`/`LABEL=` are resolved without
udev. It does not implement the `.env`/`.entrypoint` contract or run DHCP.
The selected init runs as PID 1 in a new session with `/dev/console` as its
controlling terminal, so a console shell started with `init=/bin/sh` has job
control and Ctrl+C signals its foreground job; `/dev/console` stays its
standard input and output. Use it with the `storage` or `k8s` kernel variant
when the root is ext4 or XFS; the
minimal `virtio` kernel has no on-disk filesystem drivers. The builder also
produces a `k8s` variant (`make -C extra/linux-kernel kernel-k8s`), which is the
storage kernel plus Kubernetes prerequisites: `/proc/config.gz`
(`CONFIG_IKCONFIG_PROC`, so kubeadm can parse the kernel config without
`modprobe`), `CONFIG_CGROUP_HUGETLB` (fixing kubeadm's
`CGROUPS_HUGETLB: missing` warning and exposing the cgroup v2 hugetlb
controller), kube-proxy IPVS and iptables matches, SCTP, the socket
match/TPROXY targets with IPv4/IPv6 socket lookup, raw-table CT/NOTRACK
targets and conntrack zones, the XFRM/IPsec framework
(`CONFIG_XFRM`/`CONFIG_XFRM_USER`/`CONFIG_XFRM_ALGO`), ebtables,
Geneve/IP-in-IP/GRE plus tc/eBPF (cgroup classid, FQ, and LWTUNNEL) for CNI
plugins, dummy net devices, ethtool netlink, multiple routing tables and FIB
rules for policy routing, and an active eBPF LSM (`CONFIG_BPF_LSM` in
`CONFIG_LSM`) with vmlinux BTF for LSM program loading.
LVM, dm-crypt,
MD/RAID, and iSCSI roots still need a distribution-specific initramfs with the
matching tools. For a writable overlay root, use
`initramfs-lightvm-overlay-rootfs` (`make -C extra/linux-kernel
initramfs-overlay-rootfs`) and set `overlay-rootfs=true`. Disks with serials
`overlay=<N>` are sorted by N; the highest N is the writable upper layer and
the rest are lower layers, with higher-numbered lower layers taking precedence.
The initramfs also accepts `overlay:<N>` and `overlay-<N>`, the forms Rookery's
disk-serial validation allows. On the upper filesystem it uses `upper/` and
`work/` (override with `overlay-upper-dir=`/`overlay-work-dir=`). The upper is
mounted with `index=off,metacopy=off,redirect_dir=nofollow,uuid=null` so it can
be reused with a different lower filesystem. Pair it with the `storage` or
`k8s` kernel, and note that it hands the init the same console session as the
disk-root image.
The LightVM disk picker also
has an optional per-disk serial field, matching the VM disk picker. Every definition has at least one
console (up to 32); the first is exposed to the guest as
`org.example.console`, and each additional console uses
`org.example.console.<N>`. New definitions default the
kernel command line to `console=hvc0 rdinit=/init`. **Create** adds the
definition and boots it right away, so a new LightVM appears running unless the
start fails (in which case Rookery removes the definition again and reports the
error). **Start** launches a stopped definition, running QEMU with the kernel
and initramfs, one virtio drive per attached disk in attachment order, one
`vhost-user-fs-pci` device per host-directory share, one virtio
console Unix socket per configured console in the QEMU run directory, the
selected cgroup class, and vhost-user interfaces. Rookery uses
`-display none` rather than `-nographic` because QEMU does not allow
`-nographic` together with `-daemonize`. **Stop** terminates the process.
Status and desired state are reconciled after API/VPP restarts. An
**ephemeral** LightVM is one-shot: QEMU starts with `-no-reboot` and the
kernel command line gets `panic=-1` (unless an explicit `panic=` is supplied),
so a guest reboot, kernel panic, or poweroff ends the process. Rookery then
removes the attempt container, virtiofsd processes, config drive, and console
sockets, deletes the definition, and releases its disk and interface
attachments so other VMs can use them; the disk and network records themselves
are kept. An explicit **Stop** on an ephemeral LightVM does the same. Ephemeral
definitions are not restarted automatically after an API or host restart. For an
image-backed definition, Rookery uses `buildah` to pull `image` only if it is
missing, creates
an **ephemeral writable** attempt container named
`rookery-lightvm-<uuid>-<token>`, mounts its rootfs, writes the environment as
`<rootfs>/.env` (one `NAME=value` per line) and an executable
`<rootfs>/.entrypoint` script. Path mode writes the executable path and
arguments; script mode writes the supplied content, adding `#!/bin/sh` only
when no shebang is present. Rookery starts `virtiofsd` on
`<run-dir>/lightvm-<uuid>-<token>.virtiofs.sock`, and passes a
`vhost-user-fs-pci` device with tag `rootfs` to QEMU. For a disk-backed
definition with environment or startup data, Rookery instead passes the
read-only `rookery-config` virtio-blk device described above. Each host-directory share
gets its own attempt-scoped virtiofsd process/socket and QEMU device; the guest
image chooses whether and where to mount each tag. Read-only shares start
virtiofsd with `--readonly`. Parse failures, stopped
containers, and stale attempt resources are cleaned up on the next stop/delete. The
container-root initramfs mounts that tag, loads `/rootfs/.env`, and execs
`/rootfs/.entrypoint` as PID 1, so an entrypoint exit is a guest exit: the
kernel panics, and `panic=-1` plus QEMU `-no-reboot` then end an ephemeral
LightVM instead of leaving it running under a supervisor. Rookery does not
modify `append`. In this mode the guest writes to its own rootfs overlay and those
writes are discarded when the LightVM stops, because the container is unmounted
and removed. The UI environment editor accepts one `NAME=value` per line; blank
lines, `export ` prefixes, and `#` comments are ignored, and names must match
`[A-Za-z_][A-Za-z0-9_]*`. Values are written verbatim on a single line. The
`.entrypoint` script is generated with the executable path and argument list,
using shell quoting, or from inline script content; both are mode `0755`.
`virtiofsd` is resolved next to the `rookery`
executable unless `-virtiofsd-bin` is set. The container image/environment/
executable fields are not passed over the kernel cmdline for image-backed
definitions; the initramfs supplies its own contract. Disk-backed definitions
receive them only through the `rookery-config` block device. `/api/status` includes a `lightvm` component that
reports whether `buildah` and `virtiofsd` are available. Image-backed
definitions need both tools; disk-backed definitions need only virtiofsd when
they have host-directory shares. The LightVM tab disables Start only for
definitions that need a missing tool. Run `make virtiofsd` (or
`make -C extra/virtiofsd virtiofsd`) to download the upstream static x86_64 binary into
`extra/virtiofsd/`; `make release` includes it next to `rookery`.
While a LightVM is running, the API returns `console_socket` for the first
console and a `consoles` list whose entries include the console ID, name,
guest port name, and host socket path. There is no graphical display or VNC
device. The table's **Console** action opens
`/lightvm-console.html?vm=<uuid>`, an xterm.js terminal connected through
`/ws/lightvms/{id}/console?console=<id>`. The page shows a console selector
when the LightVM has more than one port, and switching consoles reconnects the
terminal to that port's socket. The page uses bundled JetBrains Mono and lets
each user choose a persisted color theme (green/white/amber/blue on black,
solarized dark, or black on white) and font size. It also has buttons for
common control chords (Ctrl+C/D/Z/A/E/K/U/W/L/R, Esc, Tab); the **Ctrl** button
latches for the next key so arbitrary Ctrl+key combinations can be sent.
Console access follows `console_enabled` and is checked by the server; disable
it to block new and existing console sessions. For scripted access without the
UI, `POST /api/lightvm/instances/{id}/console-access` issues a bearer token and
absolute WebSocket path (plus a ready-to-use URL for HTTP requests) valid for a
requested duration of up to 24 hours. Only
the token hash is stored. The token-authenticated
`/ws/lightvm-console/{token}` route works from a plain WebSocket client and is
also exposed on the public mTLS HTTP listener. The server still requires
`console_enabled` and a running LightVM, and closes open sessions on expiry,
stop, or when console access is disabled. Interfaces and disks can belong
to either a VM or a LightVM, not both. A paused LightVM reports
`run_state=paused` or `paused (io-error)`; stop and start it to recover.

The LightVM table's **Monitor** action opens the same live telemetry dialog as
VMs. It samples `GET /api/lightvm/instances/{id}/metrics` every two seconds and
shows CPU usage, RSS/virtual memory, disk read and write rates, per-block-device
totals and failed-operation counters, VPP vhost interface RX/TX rates, uptime,
and PID. It keeps 60 samples (about two minutes) for the CPU, memory, disk, and
network history charts. As with VMs, these are process- and interface-level
metrics, not guest-OS metrics. Block-device counters come from the LightVM's
QEMU QMP socket; restart a LightVM started by an older server once to enable
them. Network counters use the VPP vhost interfaces attached to the LightVM.
The dialog's **Expand** and **Full page** actions work the same way as for VMs;
the full-page URL is `/monitor.html?kind=lightvm&id=<uuid>`.


## VM lifecycle and console

Each VM has a UUID. Creating a VM launches QEMU immediately with `-accel kvm`,
every attached thin-LVM disk as a virtio drive (in attachment order), and the
optional ISO as a read-only CD-ROM. Attached network interfaces become
vhost-user virtio-net devices with their stored MAC addresses. VMs with
attached interfaces also get a shared `memory-backend-memfd` and a single NUMA
node, because vhost-user backends such as VPP cannot map guest virtqueues from
anonymous RAM. If VPP shows a vhost interface as link-down with zero memory
regions, check that the QEMU process has this shared memory backend. If QEMU
cannot start, the API removes the new VM record again and reports the error, so
a failed create leaves no VM behind. The **Start** action launches a VM that was
explicitly stopped, and **Stop** shuts it down.

Rookery stores a desired power state per VM. Starting a VM (or creating one)
marks it as wanting to run, and stopping it marks it as wanting to stay down.
On API startup, and after VPP is rebuilt, every VM that wants to run but has no
live QEMU process is started again — so VMs that were running when the host
rebooted come back, while VMs that were stopped explicitly stay down. Startup
auto-start runs after the VPP bridge domains and vhost-user interfaces are
restored, and failures are logged without stopping the API.

Autostart (for both VMs and LightVMs, sharing one budget) launches desired-running
workloads in batches: it starts up to `-autostart-batch-size` workloads
(default `5`), waits `-autostart-batch-delay` (default `30s`), then starts the
next batch. Already-running workloads and explicitly stopped ones do not consume
the budget. This bounds the boot storm after a host reboot; set the delay to `0`
to remove the pause or increase the batch size to start more workloads per wave.
The autostart pass runs asynchronously after the VPP rebuild completes, so a
paced pass does not block later VPP reconciliation.

The **Monitor** action opens a live telemetry dialog that samples the QEMU
process every two seconds and shows CPU usage, RSS/virtual memory, disk read
and write rates, per-block-device read/write totals and failed-operation
counters, network RX/TX rates, uptime, and PID. It also keeps 60 samples
(about two minutes) and draws CPU, memory RSS, disk I/O, and network I/O history
on embedded canvas charts. Network counters are read from the VM's VPP vhost
interfaces. It reports process- and vhost-level metrics, not guest OS metrics.
The same data is available from `GET /api/vms/{id}/metrics`; CPU, disk, and
network counters are cumulative and the UI derives rates between samples.

The monitor dialog has an **Expand** toggle that widens it into a multi-column
view with larger charts and an all-counters panel, and a **Full page** link that
opens the same telemetry in its own tab at
`/monitor.html?kind=vm&id=<uuid>` (use `kind=lightvm` for a LightVM). The full
page shows the summary cards, all four history charts, cumulative counters, and
the per-block-device table without the inventory chrome.

The **Console** action opens the embedded noVNC
client, which connects to
`/ws/vms/<uuid>/vnc`; the server proxies that WebSocket to QEMU's VNC Unix socket
in the run directory. QEMU is launched with `-nic none` plus explicit
vhost-user netdevs for interfaces attached through Rookery Networks.


## cgroup v2 resource limits

Settings → **Cgroup v2 resources** configures a host-wide parent cgroup and
reusable **classes** for QEMU. When enabled, every QEMU process is launched
there, using `clone3(CLONE_INTO_CGROUP)` when the kernel supports it and an
explicit `cgroup.procs` move otherwise. Rookery creates:

- `<cgroup-root>/shared` for VMs without a class.
- `<cgroup-root>/<path>` for each class path, for example
  `<cgroup-root>/prod/web/frontend`.

Class names are slash-separated paths such as `prod`, `prod/web`, or
`prod/web/frontend`, nested up to three levels below `rookery-cgroup`. Define
the parent class first; the tree editor shows the hierarchy. VMs are assigned
only to leaf classes so a class node that has child classes stays free of
processes while controllers are distributed, satisfying cgroup v2's
no-internal-process rule. Parent classes group children and can carry inherited
limits. Class values inherit from the host and parent class when omitted.

Host and class settings map to cgroup v2 attributes:

- CPU cores → `cpuset.cpus`; memory nodes → `cpuset.mems`
- total/per-class memory → `memory.max`
- CPU weight → `cpu.weight`
- per-block-device bandwidth/IOPS → `io.max` (`rbps`, `wbps`, `riops`, `wiops`)
- per-block-device weight → `io.weight`

The UI lists online CPUs and whole block devices from `/sys/class/block`.
Devices are resolved to their major/minor numbers when limits are applied.
`io.weight` requires a kernel with the BFQ I/O scheduler; hosts without it
return an error when a weight is requested instead of silently ignoring it.
Class limits require host-wide cgroup limits to be enabled. When host-wide
limits are disabled, Rookery moves all running QEMU processes out of the
Rookery cgroups and removes the hierarchy; VMs start without cgroup limits until
host-wide limits are enabled again. Enabling host-wide limits applies the
current class assignments to all running VMs.

VMs store only a `cgroup_class` name. A VM without a class runs in the shared
child cgroup and inherits host ceilings. Assigning a class applies that class's
CPU, memory, CPU weight, and I/O limits. Saving a VM applies its class change
immediately (when cgroup limits are enabled): Rookery moves the running QEMU
process (all of its threads) into the shared or leaf class cgroup as needed,
without stopping it. Saving host-wide settings also re-places every running VM
immediately. Shrinking the host CPU or memory-node set clamps running child
cgroups to the remaining CPUs/nodes so the parent update can succeed. Removing
a class that is still assigned to a VM is rejected while cgroup limits are
enabled; reassign the VM first. If the host rejects a limit (for example because
the cgroup2 delegation is missing or a CPU set is outside the parent set), the
API rolls the settings back and reports the kernel error. If the settings save
but one running VM cannot accept the new limits, the API reports that VM.

`GET`/`PUT /api/cgroup-settings` manage the host configuration and classes,
`GET /api/cgroup-usage` returns live memory, CPU, task, and I/O counters for the
root, shared, and class cgroups, and `GET /api/host/block-devices` lists devices
for the I/O picker. Settings polls cgroup usage every two seconds while visible
and derives CPU cores and I/O rates from consecutive samples.

## Flags and environment variables

| Flag              | Environment variable   | Default             | Used by         | Description |
| ----------------- | ---------------------- | ------------------- | --------------- | ----------- |
| `-config`         | `ROOKERY_CONFIG`       | —                   | `serve`, `init`, `create-client-cert`, `vnfs` | YAML configuration file |
| `-addr`           | `ROOKERY_ADDR`       | `127.0.0.1:8080`    | `serve`         | HTTP listen address |
| `-db`             | `ROOKERY_DB`         | `rookery.db`      | `serve`, `create-client-cert` | SQLite database path |
| `-rate-limit`     | `ROOKERY_RATE_LIMIT` | `3`                 | `serve`         | HTTP requests per second for each URL path; `0` disables |
| `-vg`             | `ROOKERY_VG`         | empty               | `serve`, `init` | Bootstrap LVM volume group; optional for `serve` |
| `-thin-pool`      | `ROOKERY_THIN_POOL`  | `rookery`         | `serve`, `init` | Bootstrap thin pool name or `<vg>/<name>`; `serve` can use UI backends instead |
| `-vpp-socket`     | `ROOKERY_VPP_SOCKET` | `/run/vpp/api.sock` | `serve`, `init`, `vnfs` | VPP binary API Unix socket |
| `-qemu-bin`       | `ROOKERY_QEMU_BIN`   | `qemu-system-x86_64`| `serve`         | QEMU system emulator binary |
| `-run-dir`        | `ROOKERY_RUN_DIR`    | `/run/rookery`    | `serve`, `vnfs` | QEMU pid/VNC sockets; VNF state and lease files |
| `-lightvm-dir`    | `ROOKERY_LIGHTVM_DIR`| `/var/lib/rookery/lightvm` | `serve` | Uploaded LightVM kernels and initramfs files |
| `-buildah-bin`    | `ROOKERY_BUILDAH_BIN`| `buildah`          | `serve` | buildah binary for LightVM image pull/mount |
| `-virtiofsd-bin`  | `ROOKERY_VIRTIOFSD_BIN` | `virtiofsd` next to `rookery` | `serve` | virtiofsd binary for LightVM rootfs sharing |
| `-cgroup-root`    | `ROOKERY_CGROUP_ROOT`| `/sys/fs/cgroup/rookery-cgroup` | `serve`   | Parent cgroup v2 for QEMU resource limits |
| `-memif-dir`      | `ROOKERY_MEMIF_DIR`    | `/run/rookery/memif`| `serve`         | VNF memif socket directory |
| `-vhost-dir`      | `ROOKERY_VHOST_DIR`  | `/run/vpp`          | `serve`, `vnfs` | VPP vhost-user socket directory |
| `-vnf-addr`       | `ROOKERY_VNF_ADDR`   | `unix:///run/rookery/vnfs.sock` | `serve` | VNF daemon control address (`unix://` or `tcp://`) |
| `-log-level`      | `ROOKERY_LOG_LEVEL`  | `info`              | `serve`, `vnfs` | `trace`, `debug`, `info`, `warn`, or `error` |
| `-log-format`     | `ROOKERY_LOG_FORMAT` | `console`           | `serve`, `vnfs` | `console` or `json` |
| `-check-interval` | —                      | `10s`               | `serve`         | Readiness recheck interval |
| `-autostart-batch-size` | `ROOKERY_AUTOSTART_BATCH_SIZE` | `5` | `serve` | Desired-running VMs and LightVMs started per autostart batch |
| `-autostart-batch-delay` | `ROOKERY_AUTOSTART_BATCH_DELAY` | `30s` | `serve` | Wait between autostart batches; `0` disables the pause |
| `-dhcp-transport` | `ROOKERY_DHCP_TRANSPORT` | `memif`         | `serve`         | DHCP VNF transport: `memif` or `tap` (DHCPv4 only) |
| `-gateway-addr`   | `ROOKERY_GATEWAY_ADDR` | —                 | `serve`         | Optional grpc-gateway HTTP listen address |
| `-mtls-addr`      | `ROOKERY_MTLS_ADDR`    | `:8443`             | `serve`         | Public mTLS API listen address; empty disables |
| `-mtls-sans`      | `ROOKERY_MTLS_SANS`    | —                   | `serve`         | Extra comma-separated DNS/IP SANs for the mTLS server certificate |
| `-grpc-mtls-addr` | `ROOKERY_GRPC_MTLS_ADDR` | `:9443`            | `serve`         | Public mTLS gRPC listen address; empty disables |
| `-pki-dir`        | `ROOKERY_PKI_DIR`      | `/var/lib/rookery/pki` | `serve`, `create-client-cert` | PKI directory (CA and server certificate; also used for client issuance) |
| `-pki-mode`       | `ROOKERY_PKI_MODE`     | `managed`           | `serve`, `create-client-cert` | `managed` creates/renews the CA and server certificate; `existing` loads provisioned files and never writes them |
| `-pki-ca-cert`    | `ROOKERY_PKI_CA_CERT`  | `<pki-dir>/ca.pem`  | `serve`, `create-client-cert` | CA certificate file |
| `-pki-ca-key`     | `ROOKERY_PKI_CA_KEY`   | `<pki-dir>/ca-key.pem` | `serve`, `create-client-cert` | CA private key file; optional for serving in `existing` mode |
| `-pki-server-cert` | `ROOKERY_PKI_SERVER_CERT` | `<pki-dir>/server.pem` | `serve` | Server certificate file |
| `-pki-server-key` | `ROOKERY_PKI_SERVER_KEY` | `<pki-dir>/server-key.pem` | `serve` | Server private key file |
| `-pki-client-dir` | `ROOKERY_PKI_CLIENT_DIR` | — | `serve`, `create-client-cert` | Directory of allowlisted client certificate PEM files; empty accepts any CA-signed client |
| `-grpc-addr`      | `ROOKERY_GRPC_ADDR`  | —                   | `serve`         | Optional gRPC listen address |
| `-days`           | —                      | `365`               | `create-client-cert` | Client certificate validity in days (maximum 3650) |
| `-out-dir`        | —                      | `.`                 | `create-client-cert` | Directory for `<name>.crt`, `<name>.key`, and `<name>-ca.crt` |
| `-force`          | —                      | `false`             | `create-client-cert` | Overwrite existing output files |
| `-size`           | —                      | `100%FREE`          | `init`          | Thin pool size when creating |

The database directory is created automatically and migrations run on startup.
Set `-addr :8080` to expose the server beyond localhost. The rate limit applies
per URL path, and requests over it receive `429 Too Many Requests` with
`Retry-After: 1`.

`vnfs` starts with `-config`, `-vpp-socket`, `-listen`, `-run-dir`,
`-vhost-dir`, `-log-level`, and `-log-format`; `-listen` defaults to
`unix:///run/rookery/vnfs.sock` and accepts `tcp://host:port`.


## YAML configuration

`rookery serve`, `rookery init`, and `vnfs` accept a YAML file through
`-config /path/to/config.yaml` or `ROOKERY_CONFIG`. A single file can hold both
an `api:` section and a `vnf:` section; each binary reads its own section. The
repository contains a documented `config.example.yaml`.

Precedence is:

```text
command-line flags > environment variables > YAML file > built-in defaults
```

Unknown YAML fields are rejected so typos do not silently fall back to
defaults. Durations use Go syntax (`10s`, `2m`); the API rate limit is a number
(`0` disables it). For example:

```yaml
api:
  vg: vg0
  thin_pool: rookery
  vpp_socket: /run/vpp/api.sock
  addr: 127.0.0.1:8080
  db: /var/lib/rookery/rookery.db
  check_interval: 10s
  autostart_batch_size: 5
  autostart_batch_delay: 30s
  rate_limit: 3
  lightvm_dir: /var/lib/rookery/lightvm
  buildah_bin: buildah
  virtiofsd_bin: ""
  cgroup_root: /sys/fs/cgroup/rookery-cgroup
  log_level: info
  mtls_addr: ":8443"
  # managed (default) creates/renews the CA and server certificate.
  # existing loads provisioned files and never writes them.
  pki_mode: managed
  pki_ca_cert: ""
  pki_ca_key: ""
  pki_server_cert: ""
  pki_server_key: ""
  # Optional: only accept client certificates whose public PEM is in this
  # directory. Empty keeps the CA-wide client trust behavior.
  pki_client_dir: ""

vnf:
  vpp_socket: /run/vpp/api.sock
  listen: unix:///run/rookery/vnfs.sock
  run_dir: /run/rookery
  vhost_dir: /run/vpp
  log_level: info
```

Then both processes can use the same file:

```sh
sudo rookery serve -config /etc/rookery/config.yaml
sudo vnfs -config /etc/rookery/config.yaml
```

When the `vnf` section omits `vpp_socket`, `run_dir`, or `vhost_dir`, the values
from the `api` section are used. `rookery init` also reads the `api` section,
using `init_size` for its `-size` default.
