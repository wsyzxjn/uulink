import type {
  AccountInfo,
  BackendProbeResult,
  ConfigPayload,
  ConfigUpdate,
  DashboardStatus,
  DeviceInfo,
  LogEntry,
  ManagedTunnel,
  QRLoginStatus,
  StartTunnelRequest,
} from "@/types/uulink";
import { normalizeBackendUrl } from "@/lib/backends";

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

export function createApiClient(rawBaseUrl: string, rawToken?: string) {
  const baseUrl = normalizeBackendUrl(rawBaseUrl);
  const token = rawToken?.trim() || "";

  async function request<T>(path: string, init?: RequestInit): Promise<T> {
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
    };
    if (token) {
      headers.Authorization = `Bearer ${token}`;
    }
    if (init?.headers) {
      Object.assign(headers, init.headers);
    }
    const res = await fetch(`${baseUrl}${path}`, {
      ...init,
      headers,
    });
    const text = await res.text();
    let data: unknown = {};
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        throw new ApiError(text || `HTTP ${res.status}`, res.status);
      }
    }
    if (!res.ok) {
      const errMsg =
        typeof data === "object" && data !== null && "error" in data
          ? String((data as { error: unknown }).error)
          : `HTTP ${res.status}`;
      throw new ApiError(errMsg, res.status);
    }
    return data as T;
  }

  return {
    baseUrl,
    hasToken: Boolean(token),
    getStatus: (signal?: AbortSignal) => request<DashboardStatus>("/api/status", { signal }),
    getAccount: () => request<AccountInfo>("/api/account"),
    startQRLogin: () => request<QRLoginStatus>("/api/auth/qr/start", { method: "POST" }),
    getQRStatus: () => request<QRLoginStatus>("/api/auth/qr/status"),
    cancelQRLogin: () => request<{ ok: boolean }>("/api/auth/qr/cancel", { method: "POST" }),
    sendSMSCode: (country_code: string, mobile: string) =>
      request<{ ok: boolean; msg?: string }>("/api/auth/sms/send", {
        method: "POST",
        body: JSON.stringify({ country_code, mobile }),
      }),
    loginSMS: (country_code: string, mobile: string, code: string) =>
      request<{ ok: boolean; user_id: string; nickname: string }>("/api/auth/sms/login", {
        method: "POST",
        body: JSON.stringify({ country_code, mobile, code }),
      }),
    logout: () => request<{ ok: boolean }>("/api/auth/logout", { method: "POST" }),
    getDevices: () => request<{ devices: DeviceInfo[]; requires_login: boolean }>("/api/devices"),
    getConfig: () => request<ConfigPayload>("/api/config"),
    saveConfig: (payload: ConfigUpdate) =>
      request<{ ok: boolean }>("/api/config", {
        method: "PUT",
        body: JSON.stringify(payload),
      }),
    getTunnels: (signal?: AbortSignal) =>
      request<{ tunnels: ManagedTunnel[] }>("/api/tunnels", { signal }),
    startTunnel: (payload: StartTunnelRequest) =>
      request<ManagedTunnel>("/api/tunnels", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
    stopTunnel: (id: string, remove = false) =>
      request<{ ok: boolean }>(
        `/api/tunnels/${encodeURIComponent(id)}${remove ? "?remove=true" : ""}`,
        {
          method: "DELETE",
        },
      ),
    restartTunnel: (id: string) =>
      request<ManagedTunnel>(`/api/tunnels/${encodeURIComponent(id)}/restart`, {
        method: "POST",
      }),
    queryShareInfo: (id: string) =>
      request<Record<string, unknown>>("/api/share/info", {
        method: "POST",
        body: JSON.stringify({ id }),
      }),
    getLogs: () => request<{ entries: LogEntry[]; level: string }>("/api/logs"),
    logStreamUrl: () => {
      const base = `${baseUrl}/api/logs/stream`;
      return token ? `${base}?token=${encodeURIComponent(token)}` : base;
    },
  };
}

export type ApiClient = ReturnType<typeof createApiClient>;

export async function probeBackend(
  rawBaseUrl: string,
  token?: string,
): Promise<BackendProbeResult> {
  const controller = new AbortController();
  const timeout = window.setTimeout(() => controller.abort(), 5000);
  const started = performance.now();
  try {
    const client = createApiClient(rawBaseUrl, token);
    const status = await client.getStatus(controller.signal);
    return {
      state: "online",
      latencyMs: Math.max(1, Math.round(performance.now() - started)),
      hostname: status.hostname,
      version: status.version,
      activeTunnels: status.active_tunnels,
    };
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return {
        state: "unauthorized",
        error: "需要访问令牌或令牌无效 (401)",
      };
    }
    return {
      state: "offline",
      error: err instanceof Error ? err.message : String(err),
    };
  } finally {
    window.clearTimeout(timeout);
  }
}

/* ==========================================================================
   Interactive Demo Data (used only when backend `uulink dashboard` is offline)
   ========================================================================== */

export const DEMO_STATUS: DashboardStatus = {
  version: "v0.1.7",
  commit: "a94c21f",
  build_date: "2026-11-30T10:00:00Z",
  version_full: "uulink v0.1.7 (commit: a94c21f) darwin/arm64",
  goos: "darwin",
  goarch: "arm64",
  config_path: "config.json",
  uptime_seconds: 3842,
  log_level: "info",
  hostname: "Amatsuka-MacStudio",
  platform: 4,
  client_id: "8F3C9A2E-4D1B-4910-B7E2-910C2F4E88A1",
  device_id: "aea8842c01f9a001",
  user_id: "uu_user_8842091",
  has_jwt: true,
  unbound_device: "ub_7710a29f",
  share_id: "266444253",
  custom_code: "UULink2026",
  session_mode: "auto",
  sessions: 4,
  allow_lan: false,
  allowed_ports: [22, 3389, 8080, 25565],
  mappings_count: 3,
  active_tunnels: 2,
  total_tunnels: 2,
};

export const DEMO_ACCOUNT: AccountInfo = {
  logged_in: true,
  valid: true,
  user_id: "uu_user_8842091",
  nickname: "UU极客主机",
  device_id: "aea8842c01f9a001",
  client_id: "8F3C9A2E-4D1B-4910-B7E2-910C2F4E88A1",
  hostname: "Amatsuka-MacStudio",
};

export const DEMO_DEVICES: DeviceInfo[] = [
  {
    device_id: "aea8842c01f9a001",
    alias: "Amatsuka-MacStudio",
    status: "CONNECTED",
    platform: 4,
    client_id: "8F3C9A2E-4D1B",
    version_name: "4.48.4",
    is_current: true,
  },
  {
    device_id: "aea8842c01f9a002",
    alias: "HomePC-RTX4090",
    status: "CONNECTED",
    platform: 1,
    client_id: "MG-991a0e",
    version_name: "4.48.4",
    is_current: false,
  },
  {
    device_id: "aea8842c01f9a003",
    alias: "Lab-Linux-NAS",
    status: "CONNECTED",
    platform: 4,
    client_id: "3D21F0B1",
    version_name: "4.48.4",
    is_current: false,
  },
  {
    device_id: "aea8842c01f9a004",
    alias: "Office-Workstation",
    status: "OFFLINE",
    platform: 1,
    client_id: "MG-72bc44",
    version_name: "4.46.1",
    is_current: false,
  },
];

export const DEMO_CONFIG: ConfigPayload = {
  hostname: "Amatsuka-MacStudio",
  platform: 4,
  allow_lan: false,
  allowed_ports: [22, 3389, 8080, 25565],
  session_mode: "auto",
  sessions: 4,
  custom_code: "UULink2026",
  share_id: "266444253",
  share_code: "6W44YBPL",
  mappings: [
    { local_host: "127.0.0.1", local_port: 13389, remote_host: "127.0.0.1", remote_port: 3389 },
    { local_host: "127.0.0.1", local_port: 2222, remote_host: "127.0.0.1", remote_port: 22 },
    { local_host: "0.0.0.0", local_port: 25565, remote_host: "127.0.0.1", remote_port: 25565 },
  ],
  network: {
    api_timeout_seconds: 60,
    signaling_timeout_seconds: 10,
    control_ack_timeout_seconds: 15,
    transport_timeout_seconds: 30,
    connect_timeout_seconds: 10,
    half_close_timeout_seconds: 60,
    keepalive_seconds: 30,
    udp_buffer_bytes: 4194304,
    sctp_receive_buffer_bytes: 4194304,
    sctp_min_cwnd_bytes: 131072,
    sctp_cwnd_ca_step_bytes: 32768,
    sctp_rto_max_ms: 1500,
    session_limit: 16,
  },
  log_level: "info",
  client_id: "8F3C9A2E-4D1B-4910-B7E2-910C2F4E88A1",
  device_id: "aea8842c01f9a001",
  user_id: "uu_user_8842091",
  unbound_device_id: "ub_7710a29f",
  has_jwt: true,
};

export const DEMO_TUNNELS: ManagedTunnel[] = [
  {
    id: "tun-demo-1",
    kind: "connect",
    label: "设备隧道 · HomePC-RTX4090",
    status: "running",
    device_id: "aea8842c01f9a002",
    transport: "auto",
    sessions: 4,
    rules: [
      {
        ID: "1001",
        LocalHost: "127.0.0.1",
        LocalPort: 13389,
        TargetHost: "127.0.0.1",
        TargetPort: 3389,
      },
      {
        ID: "1002",
        LocalHost: "127.0.0.1",
        LocalPort: 2222,
        TargetHost: "127.0.0.1",
        TargetPort: 22,
      },
    ],
    allow_lan: false,
    lan_discovery: false,
    started_at: new Date(Date.now() - 42 * 60 * 1000).toISOString(),
    restarts: 0,
    path_mode: "direct",
    rtt_ms: 14.2,
    active_sessions: 1,
    active_streams: 3,
    total_streams: 19,
    bytes_sent: 48_620_400,
    bytes_received: 214_830_900,
    tx_bps: 184_320,
    rx_bps: 1_264_000,
    local_addr: "192.168.31.14:51842/host",
    remote_addr: "192.168.31.88:59210/srflx",
  },
  {
    id: "tun-demo-2",
    kind: "share_serve",
    label: "远程协助 · 固定验证码",
    status: "running",
    share_id: "266444253",
    share_code: "UULink2026",
    custom_code: "UULink2026",
    auth_mode: "custom",
    transport: "auto",
    sessions: 4,
    rules: [
      {
        ID: "2001",
        LocalHost: "0.0.0.0",
        LocalPort: 25565,
        TargetHost: "127.0.0.1",
        TargetPort: 25565,
      },
    ],
    allow_lan: false,
    lan_discovery: true,
    lan_motd: "Minecraft Server via uulink",
    started_at: new Date(Date.now() - 18 * 60 * 1000).toISOString(),
    restarts: 0,
    path_mode: "relay",
    rtt_ms: 38.6,
    active_sessions: 4,
    active_streams: 2,
    total_streams: 7,
    bytes_sent: 12_480_000,
    bytes_received: 31_920_000,
    tx_bps: 42_600,
    rx_bps: 128_400,
    local_addr: "103.112.40.18:40112/relay",
    remote_addr: "103.112.40.19:53884/relay",
  },
];

export const DEMO_LOGS: LogEntry[] = [
  {
    id: 1,
    timestamp: new Date(Date.now() - 120000).toISOString(),
    level: "INFO",
    message: "session policy: mode=auto target=4",
  },
  {
    id: 2,
    timestamp: new Date(Date.now() - 95000).toISOString(),
    level: "INFO",
    message: "joining remote device aea8842c01f9a002 (HomePC-RTX4090)",
  },
  {
    id: 3,
    timestamp: new Date(Date.now() - 88000).toISOString(),
    level: "INFO",
    message: "[peer] ICE direct P2P host/srflx candidate pair nominated (RTT 14ms)",
  },
  {
    id: 4,
    timestamp: new Date(Date.now() - 85000).toISOString(),
    level: "INFO",
    message: "port forwarding active: 127.0.0.1:13389 -> peer-target 127.0.0.1:3389 (rule 1001)",
  },
  {
    id: 5,
    timestamp: new Date(Date.now() - 40000).toISOString(),
    level: "INFO",
    message: "custom assistance ready: connect_id=266444253 custom_code=UULink2026",
  },
  {
    id: 6,
    timestamp: new Date(Date.now() - 15000).toISOString(),
    level: "INFO",
    message:
      "security policy: target restricted to trusted loopback services (localhost/127.0.0.1)",
  },
];
