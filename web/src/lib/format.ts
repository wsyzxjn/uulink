import type { ManagedTunnel, PortMapping, TunnelKind, TunnelStatus } from "@/types/uulink";

export function formatConnectID(id?: string): string {
  if (!id) return "--- --- ---";
  const clean = id.replace(/\s+/g, "");
  if (clean.length === 9) {
    return `${clean.slice(0, 3)} ${clean.slice(3, 6)} ${clean.slice(6, 9)}`;
  }
  return clean;
}

export function formatUptime(seconds: number): string {
  if (!seconds || seconds < 0) return "0s";
  const d = Math.floor(seconds / 86400);
  const h = Math.floor((seconds % 86400) / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = Math.floor(seconds % 60);
  if (d > 0) return `${d}d ${h}h ${m}m`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return `${s}s`;
}

export function formatRelativeTime(iso?: string): string {
  if (!iso) return "-";
  const diff = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 1000));
  if (diff < 60) return `${diff}秒前`;
  if (diff < 3600) return `${Math.floor(diff / 60)}分钟前`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}小时前`;
  return `${Math.floor(diff / 86400)}天前`;
}

export function formatTimeClock(iso?: string): string {
  if (!iso) return "--:--:--";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString("zh-CN", { hour12: false });
}

export function platformName(platform?: number): string {
  switch (platform) {
    case 1:
      return "Windows";
    case 4:
      return "macOS";
    default:
      return "自动识别";
  }
}

export function tunnelKindLabel(kind: TunnelKind): string {
  switch (kind) {
    case "serve":
      return "同账号被控";
    case "connect":
      return "同账号连接";
    case "share_serve":
      return "远程协助被控";
    case "share_join":
      return "远程协助连接";
    default:
      return kind;
  }
}

export function isActiveTunnel(tunnel: ManagedTunnel): boolean {
  return (
    tunnel.status === "running" || tunnel.status === "starting" || tunnel.status === "reconnecting"
  );
}

export function tunnelStatusMeta(status: TunnelStatus): {
  label: string;
  tone: "success" | "warning" | "danger" | "neutral" | "info";
} {
  switch (status) {
    case "running":
      return { label: "运行中", tone: "success" };
    case "starting":
      return { label: "连接中", tone: "info" };
    case "reconnecting":
      return { label: "重连中", tone: "warning" };
    case "error":
      return { label: "异常", tone: "danger" };
    case "stopped":
    default:
      return { label: "已停止", tone: "neutral" };
  }
}

export function pathModeMeta(
  mode?: string,
  transport?: string,
): {
  label: string;
  tone: "success" | "warning" | "neutral";
} {
  if (mode === "direct") {
    return { label: "P2P 直连", tone: "success" };
  }
  if (mode === "relay") {
    return { label: "TURN 中继", tone: "warning" };
  }
  if (mode === "mixed") {
    return { label: "混合路径", tone: "neutral" };
  }
  if (transport === "relay") {
    return { label: "强制中继", tone: "warning" };
  }
  return { label: "协商中", tone: "neutral" };
}

export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let idx = 0;
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }
  const decimals = idx === 0 ? 0 : value >= 100 ? 0 : value >= 10 ? 1 : 2;
  return `${value.toFixed(decimals)} ${units[idx]}`;
}

export function formatRate(bps?: number): string {
  if (!bps || bps <= 0) return "0 B/s";
  return `${formatBytes(bps)}/s`;
}

export function formatRTT(rttMs?: number): string {
  if (!rttMs || rttMs <= 0) return "";
  return rttMs < 10 ? `${rttMs.toFixed(1)} ms` : `${Math.round(rttMs)} ms`;
}

const WEB_PORTS = new Set([
  80, 443, 3000, 4173, 5000, 5173, 8000, 8080, 8081, 8443, 8888, 9000, 18080, 19800,
]);

export function isLikelyHttpPort(port: number): boolean {
  return WEB_PORTS.has(port);
}

export function localEndpointUrl(host: string, port: number): string {
  const cleanHost = host === "0.0.0.0" || host === "::" ? "127.0.0.1" : host;
  const proto = port === 443 || port === 8443 ? "https" : "http";
  return `${proto}://${cleanHost}:${port}`;
}

export function formatMappingSummary(m: PortMapping): string {
  const lh = m.local_host || "127.0.0.1";
  const rh = m.remote_host || "127.0.0.1";
  if (m.range) {
    return `${lh} [${m.range}] → ${rh}`;
  }
  return `${lh}:${m.local_port ?? "?"} → ${rh}:${m.remote_port ?? "?"}`;
}

export function generateRandomCustomCode(): string {
  const letters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz";
  const digits = "23456789";
  const all = letters + digits;
  let out = "";
  out += letters[Math.floor(Math.random() * letters.length)];
  out += digits[Math.floor(Math.random() * digits.length)];
  for (let i = 0; i < 8; i++) {
    out += all[Math.floor(Math.random() * all.length)];
  }
  return out;
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}
