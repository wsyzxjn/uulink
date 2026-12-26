export type NavTab = "overview" | "devices" | "share" | "mappings" | "logs" | "settings";

export interface PortMapping {
  protocol?: "tcp" | "udp";
  session_slot?: number;
  rule_id?: string;
  local_host?: string;
  local_port?: number | string;
  remote_host?: string;
  remote_port?: number | string;
  range?: string;
}

export interface TunnelRule {
  ID: string;
  Protocol?: "tcp" | "udp";
  SessionSlot?: number;
  LocalHost: string;
  LocalPort: number;
  TargetHost: string;
  TargetPort: number;
}

export interface NetworkSettings {
  stun_servers?: string[] | null;
  api_timeout_seconds?: number;
  signaling_timeout_seconds?: number;
  control_ack_timeout_seconds?: number;
  transport_timeout_seconds?: number;
  connect_timeout_seconds?: number;
  half_close_timeout_seconds?: number;
  keepalive_seconds?: number;
  udp_buffer_bytes?: number;
  udp_idle_timeout_seconds?: number;
  path_probe_interval_seconds?: number;
  enable_quic?: boolean | null;
  bond_tcp?: boolean;
  sctp_receive_buffer_bytes?: number;
  sctp_min_cwnd_bytes?: number;
  sctp_cwnd_ca_step_bytes?: number;
  sctp_rto_max_ms?: number;
  session_limit?: number;
}

export interface DashboardStatus {
  api_version?: number;
  quic_available?: boolean;
  version: string;
  commit: string;
  build_date: string;
  version_full: string;
  goos: string;
  goarch: string;
  config_path: string;
  uptime_seconds: number;
  log_level: string;
  hostname: string;
  platform: number;
  client_id: string;
  device_id: string;
  user_id: string;
  has_jwt: boolean;
  unbound_device: string;
  share_id: string;
  custom_code: string;
  session_mode: "auto" | "manual" | string;
  sessions: number;
  allow_lan: boolean;
  allowed_ports: number[] | null;
  mappings_count: number;
  active_tunnels: number;
  total_tunnels: number;
}

export interface AccountInfo {
  logged_in: boolean;
  valid: boolean;
  user_id?: string;
  nickname?: string;
  device_id?: string;
  client_id?: string;
  hostname?: string;
  error?: string;
}

export interface DeviceInfo {
  device_id: string;
  alias: string;
  status: string;
  platform: number;
  client_id: string;
  version_name: string;
  is_current: boolean;
}

export interface ConfigPayload {
  hostname: string;
  platform: number;
  allow_lan: boolean;
  allowed_ports: number[] | null;
  session_mode: "auto" | "manual" | string;
  sessions: number;
  custom_code: string;
  share_id: string;
  share_code: string;
  mappings: PortMapping[];
  network: NetworkSettings;
  log_level?: string;
  client_id: string;
  device_id: string;
  user_id: string;
  unbound_device_id: string;
  has_jwt: boolean;
}

export type ConfigUpdate = Partial<
  Pick<
    ConfigPayload,
    | "hostname"
    | "platform"
    | "allow_lan"
    | "allowed_ports"
    | "session_mode"
    | "sessions"
    | "mappings"
    | "network"
    | "log_level"
  >
>;

export type TunnelKind = "serve" | "connect" | "share_serve" | "share_join";
export type TunnelStatus = "starting" | "running" | "reconnecting" | "stopped" | "error";

interface SCTPStats {
  congestion_window_bytes: number;
  receiver_window_bytes: number;
  buffered_amount_bytes: number;
  smoothed_rtt_ms: number;
}

interface SessionTelemetry {
  id: string;
  queue_delay_ms?: number;
  busy?: boolean;
  bond_bytes_sent?: number;
  bond_bytes_received?: number;
  tcp_protocol?: "sctp" | "quic";
  quic?: {
    bytes_sent: number;
    bytes_received: number;
    packets_sent?: number;
    packets_lost: number;
    loss_rate?: number;
    smoothed_rtt_ms: number;
    min_rtt_ms?: number;
    datagrams?: boolean;
  };
  probe?: { samples: number; timeouts: number; last_rtt_ms?: number };
  slot?: number;
  ice?: {
    route: string;
    direct_pairs: number;
    direct_failed: number;
    direct_succeeded: number;
    packets_sent: number;
    packets_received: number;
  };
  active_streams: number;
  local_addr?: string;
  remote_addr?: string;
  bytes_sent?: number;
  bytes_received?: number;
  sctp?: SCTPStats;
}

export interface ManagedTunnel {
  official?: boolean;
  id: string;
  kind: TunnelKind;
  label: string;
  status: TunnelStatus;
  device_id?: string;
  share_id?: string;
  share_code?: string;
  custom_code?: string;
  auth_mode?: string;
  transport?: string;
  config_url?: string;
  sessions: number;
  rules: TunnelRule[];
  allow_lan: boolean;
  lan_discovery: boolean;
  lan_motd?: string;
  publish_url?: string;
  started_at: string;
  last_error?: string;
  restarts: number;
  path_mode?: "direct" | "relay" | string;
  rtt_ms?: number;
  sctp?: SCTPStats;
  session_stats?: SessionTelemetry[];
  active_sessions?: number;
  active_streams?: number;
  total_streams?: number;
  udp_ingress_dropped?: number;
  udp_migrations?: number;
  bulk_send_limit_bytes_per_second?: number;
  bond_paths?: number;
  bonded_streams?: number;
  bytes_sent?: number;
  bytes_received?: number;
  tx_bps?: number;
  rx_bps?: number;
  local_addr?: string;
  remote_addr?: string;
}

export interface StartTunnelRequest {
  official?: boolean;
  kind: TunnelKind;
  label?: string;
  device_id?: string;
  config_url?: string;
  share_id?: string;
  share_code?: string;
  custom?: boolean;
  custom_code?: string;
  auth_mode?: string;
  use_account?: boolean;
  publish_url?: string;
  publish_secret?: string;
  transport?: "auto" | "relay";
  p2p_timeout_seconds?: number;
  sessions?: string;
  allow_lan?: boolean;
  allowed_ports?: string;
  lan_discovery?: boolean;
  lan_motd?: string;
  mappings?: PortMapping[];
  use_config_mappings?: boolean;
}

export interface QRLoginStatus {
  active: boolean;
  status: "idle" | "pending" | "scanned" | "confirmed" | "expired" | "error";
  qrcode_url?: string;
  user_id?: string;
  nickname?: string;
  error?: string;
  updated_at?: string;
}

export interface LogEntry {
  id: number;
  timestamp: string;
  level: "DEBUG" | "INFO" | "WARN" | "ERROR" | string;
  message: string;
}

export interface BackendNode {
  id: string;
  name: string;
  url: string;
  token?: string;
}

export interface BackendProbeResult {
  state: "checking" | "online" | "unauthorized" | "offline";
  latencyMs?: number;
  hostname?: string;
  version?: string;
  activeTunnels?: number;
  error?: string;
}
