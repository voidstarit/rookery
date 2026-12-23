export type Network = {
  id: number;
  name: string;
  bridge_domain_id: number;
  bvi_host_name?: string;
  ipv4_gateway?: string;
  ipv4_cidr?: string;
  ipv6_cidr?: string;
  vnf_transport?: string;
  created_at?: string;
  updated_at?: string;
};

export type StartupScript = {
  enabled?: boolean;
  script?: string;
  status?: "disabled" | "pending" | "running" | "success" | "failed" | string;
  exit_code?: number;
  output?: string;
  ran_at?: string;
  updated_at?: string;
};

export type CgroupIOLimit = {
  device: string;
  read_bps?: number;
  write_bps?: number;
  read_iops?: number;
  write_iops?: number;
  weight?: number;
};

export type CgroupClass = {
  name: string;
  cpus?: string;
  memory_max_bytes?: number;
  cpu_weight?: number;
  io_limits?: CgroupIOLimit[];
};

export type CgroupSettings = {
  enabled?: boolean;
  cpus?: string;
  mems?: string;
  memory_max_bytes?: number;
  cpu_weight?: number;
  io_limits?: CgroupIOLimit[];
  classes?: CgroupClass[];
  available?: boolean;
  configured?: boolean;
  reason?: string;
  mount?: string;
  root?: string;
  online_cpus?: number[];
  cpu_model?: string;
  updated_at?: string;
};

export type CgroupUsageNode = {
  path?: string;
  name?: string;
  memory_current_bytes: number;
  memory_max_bytes: number;
  cpu_usage_usec: number;
  pids_current: number;
  pids_max: number;
  io_read_bytes: number;
  io_write_bytes: number;
  io_read_ops: number;
  io_write_ops: number;
  cpus?: string;
};

export type CgroupUsage = {
  available: boolean;
  configured: boolean;
  reason?: string;
  root: string;
  online_cpus: number;
  sampled_at?: string;
  nodes: CgroupUsageNode[];
};

export type HostBlockDevice = {
  name: string;
  path: string;
  model?: string;
  size_bytes?: number;
  major?: number;
  minor?: number;
  rotational?: boolean;
};

export type HostAttachableBlockDevice = {
  name: string;
  path: string;
  kind?: "disk" | "partition" | "lv" | "raid" | string;
  model?: string;
  size_bytes?: number;
  major?: number;
  minor?: number;
  rotational?: boolean;
  available?: boolean;
  unavailable_reason?: string;
  registered?: boolean;
  disk_id?: number;
  disk_name?: string;
  attached_vm_id?: string;
  attached_vm_name?: string;
};

export type VPPInterfaceRouteTables = {
  name: string;
  ipv4_table_id: number;
  ipv6_table_id: number;
  ipv4_table_name: string;
  ipv6_table_name: string;
};

export type NetworkPipe = {
  id: number;
  network_a_id: number;
  network_a_name: string;
  network_b_id: number;
  network_b_name: string;
  instance: number;
  parent_sw_if_index: number;
  endpoint_a_sw_if_index: number;
  endpoint_b_sw_if_index: number;
  created_at?: string;
  updated_at?: string;
};

export type Media = {
  id: number;
  name: string;
  path: string;
  size_bytes: number;
  created_at: string;
  updated_at: string;
};

export type LightVMKernel = {
  id: number;
  name: string;
  description: string;
  path: string;
  file_name: string;
  size_bytes: number;
  managed: boolean;
  created_at?: string;
  updated_at?: string;
};

export type LightVMInitramfs = {
  id: number;
  name: string;
  description: string;
  path: string;
  file_name: string;
  size_bytes: number;
  managed: boolean;
  created_at?: string;
  updated_at?: string;
};

export type LightVMEnvVar = {
  name: string;
  value: string;
};

export type LightVMConfigFile = {
  name: string;
  content: string;
};

export type LightVMConsole = {
  id: number;
  name: string;
  port_name: string;
  socket?: string;
};

export type LightVMVirtioFSShare = {
  id?: number;
  host_path: string;
  tag: string;
  read_only: boolean;
  position?: number;
};

export type LightVM = {
  id: string;
  name: string;
  description: string;
  vcpus: number;
  memory_mb: number;
  console_enabled: boolean;
  ephemeral?: boolean;
  cgroup_class?: string;
  kernel_id: number;
  kernel_name: string;
  initramfs_id: number;
  initramfs_name: string;
  image: string;
  env?: LightVMEnvVar[];
  config_files?: LightVMConfigFile[];
  executable_path?: string;
  executable_script?: string;
  executable_args?: string[];
  append: string;
  status: string;
  desired_state: string;
  console_socket?: string;
  consoles?: LightVMConsole[];
  disk_ids?: number[];
  disks?: VMDisk[];
  virtiofs_shares?: LightVMVirtioFSShare[];
  run_state?: string;
  interface_ids?: number[];
  interfaces?: VMInterface[];
  created_at?: string;
  updated_at?: string;
};

export type LightVMTemplateDisk = {
  storage_backend_id: number;
  size_gb: number;
  throttle_class_id?: number;
  serial?: string;
  storage_backend_name?: string;
  throttle_class_name?: string;
};

export type LightVMTemplateInterface = {
  network_id: number;
  ingress_acl_ids?: number[];
  egress_acl_ids?: number[];
  network_name?: string;
  ingress_acl_names?: string[];
  egress_acl_names?: string[];
};

export type LightVMTemplateSpec = {
  vcpus: number;
  memory_mb: number;
  cgroup_class?: string;
  kernel_id: number;
  initramfs_id: number;
  image: string;
  env?: LightVMEnvVar[];
  executable_path?: string;
  executable_args?: string[];
  executable_script?: string;
  append?: string;
  console_enabled?: boolean;
  consoles?: LightVMConsole[];
  virtiofs_shares?: LightVMVirtioFSShare[];
  disks?: LightVMTemplateDisk[];
  interfaces?: LightVMTemplateInterface[];
};

export type LightVMTemplate = {
  id: number;
  name: string;
  description: string;
  latest_version: number;
  latest_version_id: number;
  version_count: number;
  created_at?: string;
  updated_at?: string;
};

export type LightVMTemplateVersion = {
  id: number;
  template_id: number;
  version: number;
  spec: LightVMTemplateSpec;
  created_at?: string;
};

export type LightVMTemplateVersionSummary = {
  id: number;
  template_id: number;
  version: number;
  vcpus: number;
  memory_mb: number;
  disk_count: number;
  interface_count: number;
  created_at?: string;
};

export type LightVMGroupMember = {
  id: number;
  name: string;
  workload_id?: string;
  state: string;
  template_version: number;
  status: string;
  desired_state: string;
  last_error?: string;
  next_retry_at?: string;
  created_at?: string;
  updated_at?: string;
};

export type LightVMGroup = {
  id: number;
  name: string;
  description: string;
  template_id: number;
  template_name: string;
  template_version_id: number;
  template_version: number;
  desired_count: number;
  actual_count: number;
  running_count: number;
  provisioning_count: number;
  removing_count: number;
  drift: number;
  converged: boolean;
  paused: boolean;
  state: string;
  last_reconcile_at?: string;
  last_error?: string;
  members?: LightVMGroupMember[];
  created_at?: string;
  updated_at?: string;
};

export type DiskThrottleLimits = {
  bps_total?: number;
  bps_total_max?: number;
  bps_total_max_length?: number;
  bps_read?: number;
  bps_read_max?: number;
  bps_read_max_length?: number;
  bps_write?: number;
  bps_write_max?: number;
  bps_write_max_length?: number;
  iops_total?: number;
  iops_total_max?: number;
  iops_total_max_length?: number;
  iops_read?: number;
  iops_read_max?: number;
  iops_read_max_length?: number;
  iops_write?: number;
  iops_write_max?: number;
  iops_write_max_length?: number;
  iops_size?: number;
};

export type DiskThrottleClass = {
  id: number;
  name: string;
  description?: string;
  limits?: DiskThrottleLimits;
  disk_count?: number;
  validation_error?: string;
  created_at?: string;
  updated_at?: string;
};

export type VMDisk = {
  id: number;
  name: string;
  size_gb: number;
  size_bytes?: number;
  storage_backend_id?: number;
  storage_backend_name?: string;
  vg: string;
  thin_pool: string;
  device: string;
  source?: string;
  protocol?: string;
  serial?: string;
  read_only?: boolean;
  locator?: string;
  throttle_class_id?: number;
  throttle_class_name?: string;
};

export type VMMedia = {
  id: number;
  name: string;
  path: string;
  size_bytes: number;
};

export type VMInterface = {
  id: number;
  name: string;
  network_id: number;
  network_name: string;
  socket_path: string;
  mac: string;
  sw_if_index: number;
  ingress_acl_name?: string;
  egress_acl_name?: string;
  attached_vm_id?: string;
  attached_vm_name?: string;
  attached_lightvm_id?: string;
  attached_lightvm_name?: string;
};

export type VM = {
  id: string;
  name: string;
  description: string;
  status: string;
  vcpus: number;
  memory_mb: number;
  disk_id?: number;
  disk?: VMDisk;
  disk_ids?: number[];
  disks?: VMDisk[];
  boot_media_id?: number;
  boot_media?: VMMedia;
  interfaces?: VMInterface[];
  console_enabled: boolean;
  cgroup_class?: string;
  run_state?: string;
  created_at?: string;
  updated_at?: string;
};

export type BlockDeviceMetrics = {
  disk_id?: number;
  name?: string;
  device: string;
  read_bytes: number;
  write_bytes: number;
  read_operations: number;
  write_operations: number;
  failed_read_operations: number;
  failed_write_operations: number;
  invalid_read_operations: number;
  invalid_write_operations: number;
};

export type WorkloadMetrics = {
  running: boolean;
  pid?: number;
  uptime_seconds: number;
  cpu_seconds_total: number;
  memory_rss_bytes: number;
  memory_virtual_bytes: number;
  disk_read_bytes_total: number;
  disk_write_bytes_total: number;
  name: string;
  vcpus: number;
  memory_mb: number;
  network_rx_bytes_total: number;
  network_tx_bytes_total: number;
  network_rx_packets_total: number;
  network_tx_packets_total: number;
  sampled_at: string;
  block_devices?: BlockDeviceMetrics[];
};

export type VMMetrics = WorkloadMetrics & {
  vm_id: string;
};

export type LightVMMetrics = WorkloadMetrics & {
  lightvm_id: string;
};

export type KoujaConfig = {
  endpoint: string;
  protocol?: string;
  storage_class: string;
  initiator?: string;
  host_nqn?: string;
  ca_file?: string;
  client_cert_file?: string;
  client_key_file?: string;
  ca_pem?: string;
  client_cert_pem?: string;
  client_key_pem?: string;
  server_name?: string;
  portal?: string;
};

export type KoujaProbeResult = {
  reachable: boolean;
  ready: boolean;
  detail?: string;
  owner?: string;
  protocols?: string[];
  storage_classes?: string[];
};

export type StorageBackendConfig = {
  vg?: string;
  thin_pool?: string;
  supports_templates?: boolean;
  preparation_script?: string;
  preparation_timeout?: string;
  allow_template_delete_with_clones?: boolean;
  kouja?: KoujaConfig;
};

export type StorageBackend = {
  id: number;
  name: string;
  title: string;
  description: string;
  driver: string;
  config: StorageBackendConfig;
  disk_count: number;
  created_at: string;
  updated_at: string;
};

export type DiskAttachment = {
  workload_kind: "vm" | "lightvm" | string;
  workload_id: string;
  workload_name: string;
  position: number;
  read_only?: boolean;
};

export type Disk = {
  id: number;
  name: string;
  size_gb: number;
  size_bytes?: number;
  storage_backend_id?: number;
  storage_backend_name?: string;
  vg: string;
  thin_pool: string;
  device: string;
  source?: string;
  protocol?: string;
  locator?: string;
  throttle_class_id?: number;
  throttle_class_name?: string;
  deletion_state?: string;
  deletion_error?: string;
  attached_vm_id?: string;
  attached_vm_name?: string;
  attached_lightvm_id?: string;
  attached_lightvm_name?: string;
  read_only?: boolean;
  attachments?: DiskAttachment[];
  is_template?: boolean;
  template_disk_id?: number;
  template_disk_name?: string;
  provisioning_script?: string;
  provisioning_timeout?: string;
  created_at: string;
  updated_at: string;
};

export type ImportableDisk = {
  name: string;
  size_gb: number;
  size_bytes?: number;
  registered: boolean;
  disk_id?: number;
  attached_vm_id?: string;
  attached_vm_name?: string;
  attached_lightvm_id?: string;
  attached_lightvm_name?: string;
  storage_backend_name?: string;
};

export type VirtualInterface = {
  id: number;
  name: string;
  network_id: number;
  network_name: string;
  socket_path: string;
  mac: string;
  sw_if_index: number;
  attached_vm_id?: string;
  attached_vm_name?: string;
  attached_lightvm_id?: string;
  attached_lightvm_name?: string;
  ingress_acl_id?: number;
  ingress_acl_name?: string;
  egress_acl_id?: number;
  egress_acl_name?: string;
  ingress_acls?: string[];
  egress_acls?: string[];
  ipv4_table_id?: number;
  ipv6_table_id?: number;
  ipv4_table_name?: string;
  ipv6_table_name?: string;
  vpp_addresses?: string[];
  created_at: string;
  updated_at: string;
};

export type InterfaceCounters = {
  name: string;
  sw_if_index?: number;
  rx_packets?: number;
  tx_packets?: number;
  rx_bytes?: number;
  tx_bytes?: number;
  sampled_at?: string;
};

export type RouteTable = {
  id: number;
  name: string;
  table_id: number;
  ipv6: boolean;
  is_default?: boolean;
  interface_count?: number;
  route_count?: number;
  network_id?: number;
  managed?: boolean;
  created_at?: string;
  updated_at?: string;
};

export type Route = {
  id: number;
  route_table_id: number;
  table_id: number;
  ipv6: boolean;
  prefix: string;
  description?: string;
  next_hop: string;
  interface_id?: number;
  interface_name?: string;
  egress_interface?: string;
  preference?: number;
  count?: number;
  next_hop_table?: string;
  weight?: number;
  udp_encap?: number;
  ipv4_lookup_table?: string;
  ipv6_lookup_table?: string;
  mpls_lookup_table?: number;
  resolve_via_host?: boolean;
  resolve_via_connected?: boolean;
  rx_ipv4_interface?: string;
  rx_ipv6_interface?: string;
  out_labels?: number[];
  drop?: boolean;
  created_at: string;
  updated_at: string;
};

export type FIBPath = {
  sw_if_index: number;
  interface_name?: string;
  next_hop?: string;
  type: string;
  weight?: number;
  preference?: number;
  proto?: string;
};

export type FIBRoute = {
  prefix: string;
  table_id: number;
  ipv6: boolean;
  source: number;
  source_name: string;
  dynamic: boolean;
  stats_index?: number;
  paths?: FIBPath[];
};

export type VPPInterface = {
  name: string;
  sw_if_index: number;
  type?: string;
  mac?: string;
  mtu?: number;
  up: boolean;
  tag?: string;
};

export type PacketCaptureStatus = {
  active: boolean;
  interface?: string;
  direction?: string;
  file?: string;
  size?: number;
  max_packets?: number;
  max_bytes?: number;
  snap_length?: number;
  packets?: number;
  buffered?: number;
  started_at?: string;
  stopped_at?: string;
  raw?: string;
};

export type PacketCaptureFile = {
  name: string;
  size: number;
  modified: string;
};

export type PacketCaptureOverview = {
  status: PacketCaptureStatus;
  files: PacketCaptureFile[];
};

export type ACLRuleCounter = {
  // Proto3 JSON omits zero values; a missing index is index 0.
  acl_index?: number;
  rule_index?: number;
  action?: string;
  matched?: number;
};

export type ACLDirectionCounters = {
  matched?: number;
  denied?: number;
  permitted?: number;
  acl_indexes?: number[];
  rules?: ACLRuleCounter[];
};

export type ACLInterfaceCounters = {
  interface: string;
  sw_if_index?: number;
  ingress?: ACLDirectionCounters;
  egress?: ACLDirectionCounters;
};

export type VPPGraphNode = {
  id: string;
  label: string;
  width?: number;
  font_size?: number;
  fill?: number;
};

export type VPPGraphEdge = {
  source: string;
  target: string;
};

export type VPPGraph = {
  nodes: VPPGraphNode[];
  edges: VPPGraphEdge[];
  generated_at: string;
};

export type TraceResult = {
  node?: string;
  count?: number;
  raw: string;
  captured_at?: string;
};

export type ACLRule = {
  action: string;
  description?: string;
  protocol: string;
  source: string;
  destination: string;
  source_port_start?: number;
  source_port_end?: number;
  destination_port_start?: number;
  destination_port_end?: number;
};

export type ACL = {
  id: number;
  name: string;
  title: string;
  description: string;
  rules: ACLRule[];
  vpp_index?: number;
  created_at: string;
  updated_at: string;
};

export type VNFType = "dhcpv4" | "dhcpv6" | "nat44" | "bgp" | "dns";

/**
 * VNFBase is the identity and runtime metadata carried by every typed VNF record.
 */
export type VNFBase = {
  id: number;
  name: string;
  network_id: number;
  network_name?: string;
  enabled: boolean;
  status?: string;
  status_detail?: string;
  tap_sw_if_index?: number;
  tap_host_name?: string;
  created_at: string;
  updated_at: string;
};

/**
 * DHCPVNFRecord is one DHCPv4 or DHCPv6 VNF as returned by /api/dhcp-vnfs; its
 * static assignments and options are separate child rows summarized by counts.
 */
export type DHCPVNFRecord = VNFBase & {
  family: "dhcpv4" | "dhcpv6";
  gateway: string;
  range_start: string;
  range_end: string;
  lease_time: string;
  dns: string;
  bind_ip: string;
  transport: string;
  dns_vnf_id: number;
  dns_domain: string;
  dns_ttl: number;
  static_assignment_count: number;
  option_count: number;
  lease_count: number;
};

/**
 * DHCPVNF is a DHCP record tagged with its family for the merged inventory union.
 */
export type DHCPVNF = DHCPVNFRecord & { type: "dhcpv4" | "dhcpv6" };

/**
 * DNSVNFRecord is one DNS VNF as returned by /api/dns-vnfs; its records and
 * forwarders are separate child rows summarized by counts.
 */
export type DNSVNFRecord = VNFBase & {
  forward: boolean;
  record_count: number;
  forwarder_count: number;
};

/**
 * DNSVNF is a DNS record tagged for the merged inventory union.
 */
export type DNSVNF = DNSVNFRecord & { type: "dns" };

/**
 * NAT44VNFRecord is one NAT44 VNF as returned by /api/nat44-vnfs; its DNAT
 * rules are separate child rows summarized by a count.
 */
export type NAT44VNFRecord = VNFBase & {
  gateway: string;
  outside_interface: string;
  outside_address: string;
  outside_gateway: string;
  nat44_pool: string;
  dnat_rule_count: number;
};

/**
 * NAT44VNF is a NAT44 record tagged for the merged inventory union.
 */
export type NAT44VNF = NAT44VNFRecord & { type: "nat44" };

/**
 * BGPVNFRecord is one BGP VNF as returned by /api/bgp-vnfs. The password is
 * write-only and never appears on a read.
 */
export type BGPVNFRecord = VNFBase & {
  transport: string;
  local_as: number;
  router_id: string;
  peer_as: number;
  peer_ip: string;
  local_ip: string;
  peer_gateway: string;
  multihop_ttl: number;
  passive: boolean;
  target_table_id: number;
  next_hop: string;
  advertised_prefix_count: number;
};

/**
 * BGPVNF is a BGP record tagged for the merged inventory union.
 */
export type BGPVNF = BGPVNFRecord & { type: "bgp" };

/**
 * VNF is the tagged union the merged inventory table, dialogs, and networks
 * view use; the type tag is added by format.ts when the typed lists are merged.
 */
export type VNF = DHCPVNF | DNSVNF | NAT44VNF | BGPVNF;

/**
 * DHCPStaticAssignment reserves one IPv4 address for one MAC address.
 */
export type DHCPStaticAssignment = {
  id?: number;
  vnf_id?: number;
  mac: string;
  ip: string;
};

/**
 * DHCPOption is one extra DHCPv4 or DHCPv6 option advertised by a DHCP VNF.
 */
export type DHCPOption = {
  id?: number;
  vnf_id?: number;
  code: number;
  format: string;
  value: string;
};

/** DNSRecordType is an authoritative record type accepted by a DNS VNF. */
export type DNSRecordType = "A" | "AAAA" | "CNAME" | "TXT" | "PTR";

/**
 * DNSRecord is one local record served by a DNS VNF.
 */
export type DNSRecord = {
  id?: number;
  vnf_id?: number;
  name: string;
  type: DNSRecordType;
  value: string;
  ttl: number;
};

/**
 * DNSForwarder is one upstream resolver; position orders the forwarders.
 */
export type DNSForwarder = {
  id?: number;
  vnf_id?: number;
  address: string;
  position: number;
};

/**
 * DNATRule forwards one external port to a local address and port.
 */
export type DNATRule = {
  id?: number;
  vnf_id?: number;
  protocol: "tcp" | "udp";
  external_port: number;
  local_ip: string;
  local_port: number;
};

/**
 * BGPPrefix is one prefix advertised by a BGP VNF.
 */
export type BGPPrefix = {
  id?: number;
  vnf_id?: number;
  prefix: string;
};

export type HostInterface = {
  name: string;
  up: boolean;
  addresses?: string[];
  default_route: boolean;
  physical: boolean;
  wireless: boolean;
  in_vpp?: boolean;
  vpp_checked?: boolean;
  vpp_sw_if_index?: number;
  vpp_name?: string;
  vpp_up?: boolean;
  vpp_type?: string;
  managed?: boolean;
  vpp_addresses?: string[];
};

export type HostTap = {
  id: number;
  network_id: number;
  network_name: string;
  name: string;
  sw_if_index: number;
  ipv4_address?: string;
  vpp_addresses?: string[];
  created_at?: string;
  updated_at?: string;
};

export type VNFLease = {
  client_id: string;
  address: string;
  hostname?: string;
  expires_at: string;
  active: boolean;
};

/**
 * DHCPLeasesResponse is the lease list returned by /api/dhcp-vnfs/{id}/leases.
 */
export type DHCPLeasesResponse = {
  vnf_id: number;
  leases: VNFLease[];
};

/**
 * NAT44SessionsResponse is the translation list returned by
 * /api/nat44-vnfs/{id}/sessions.
 */
export type NAT44SessionsResponse = {
  vnf_id: number;
  sessions: string[];
};

/**
 * BGPReceivedPrefix is one prefix learned from a BGP peer.
 */
export type BGPReceivedPrefix = {
  prefix: string;
  next_hop: string;
  as_path?: number[];
};

/**
 * VNFBGPStatus is the live snapshot returned by /api/bgp-vnfs/{id}/status.
 */
export type VNFBGPStatus = {
  vnf_id: number;
  running: boolean;
  established: boolean;
  session_state: string;
  peer_address: string;
  peer_as: number;
  local_as: number;
  advertised: string[];
  received: BGPReceivedPrefix[];
};

/**
 * VNFDNSRecord is one record in the merged static and DHCP-derived DNS view.
 */
export type VNFDNSRecord = {
  name: string;
  type: string;
  value: string;
  ttl?: number;
  source: string;
  source_vnf_id?: number;
};

/**
 * VNFDNSRecordsResponse is the merged record view returned by
 * /api/dns-vnfs/{id}/record-views.
 */
export type VNFDNSRecordsResponse = {
  vnf_id: number;
  records: VNFDNSRecord[];
  dynamic_error?: string;
};

export type StatusResponse = {
  ready?: boolean;
  thin_pool?: {
    ready: boolean;
    state: string;
    detail?: string;
    vg?: string;
    name?: string;
  };
  vpp?: {
    ready: boolean;
    state?: string;
    detail?: string;
    socket?: string;
  };
  rookery_startup_script?: {
    enabled?: boolean;
    status?: string;
    exit_code?: number;
    ran_at?: string;
  };
  vpp_startup_script?: {
    enabled?: boolean;
    status?: string;
    exit_code?: number;
    ran_at?: string;
  };
  lightvm?: {
    ready: boolean;
    state?: string;
    detail?: string;
  };
};
