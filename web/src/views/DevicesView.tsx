import { useMemo, useState } from "react";
import {
  ArrowUpRight,
  Cable,
  Copy,
  Laptop,
  LogIn,
  Monitor,
  RefreshCw,
  Search,
  Server,
  Square,
} from "lucide-react";
import type { AccountInfo, DeviceInfo, ManagedTunnel, StartTunnelRequest } from "@/types/uulink";
import { copyToClipboard, isActiveTunnel, pathModeMeta, platformName } from "@/lib/format";
import { UUButton, UUInput, UUSegmented, toast } from "@/components/ui/Primitives";

interface DevicesViewProps {
  account: AccountInfo | null;
  devices: DeviceInfo[];
  tunnels: ManagedTunnel[];
  loading: boolean;
  onRefresh: () => Promise<void>;
  onOpenLogin: () => void;
  onConnectDevice: (device: DeviceInfo) => void;
  onStartTunnel: (req: StartTunnelRequest) => Promise<void>;
  onStopTunnel: (id: string, remove?: boolean) => Promise<void>;
  onNavigateOverview: () => void;
}

export function DevicesView({
  account,
  devices,
  tunnels,
  loading,
  onRefresh,
  onOpenLogin,
  onConnectDevice,
  onStartTunnel,
  onStopTunnel,
  onNavigateOverview,
}: DevicesViewProps) {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<"all" | "online" | "offline">("all");

  const activeTunnels = useMemo(() => tunnels.filter(isActiveTunnel), [tunnels]);

  const onlineCount = devices.filter(
    (device) => device.status?.toUpperCase() === "CONNECTED",
  ).length;
  const offlineCount = devices.length - onlineCount;

  const filtered = useMemo(() => {
    const keyword = query.trim().toLowerCase();
    return devices.filter((device) => {
      const online = device.status?.toUpperCase() === "CONNECTED";
      if (filter === "online" && !online) return false;
      if (filter === "offline" && online) return false;
      if (!keyword) return true;
      return (
        device.alias.toLowerCase().includes(keyword) ||
        device.device_id.toLowerCase().includes(keyword) ||
        device.version_name.toLowerCase().includes(keyword)
      );
    });
  }, [devices, query, filter]);

  const handleCopyID = async (id: string) => {
    if (await copyToClipboard(id)) {
      toast.success({ title: "已复制设备 ID", description: id });
    }
  };

  const activeServe = activeTunnels.find((t) => t.kind === "serve");
  const isExpired = Boolean(account?.logged_in && !account?.valid);

  return (
    <div>
      <header className="page-head">
        <div className="page-head-copy">
          <h1 id="devices-title" className="page-title">
            我的设备
          </h1>
          <p className="page-sub">同账号主机的在线状态、活跃隧道联动与直连入口。</p>
        </div>
        {account?.valid && (
          <div className="page-actions">
            <UUButton
              variant={activeServe ? "outline" : "secondary"}
              onClick={() =>
                activeServe
                  ? void onStopTunnel(activeServe.id, false)
                  : void onStartTunnel({ kind: "serve", use_config_mappings: true })
              }
            >
              {activeServe ? (
                <>
                  <span className="state-dot is-live" />
                  停止本机被控
                </>
              ) : (
                <>
                  <Server className="w-4 h-4" />
                  启动本机被控
                </>
              )}
            </UUButton>
            <UUButton variant="secondary" loading={loading} onClick={() => void onRefresh()}>
              <RefreshCw className="w-4 h-4" />
              刷新列表
            </UUButton>
          </div>
        )}
      </header>

      {!account?.valid ? (
        <div className="uu-panel">
          <div className="empty-state">
            <div className="empty-state-icon">
              <Laptop className="w-5 h-5" />
            </div>
            <h2>{isExpired ? "账号凭证已过期" : "登录后读取同账号设备"}</h2>
            <p>
              {isExpired
                ? account?.error || "本地登录凭证已失效，重新授权后即可同步同账号设备列表。"
                : "同账号主机可直接发起 P2P 隧道。若只想临时共享当前设备，可使用免登录的远程协助功能。"}
            </p>
            <UUButton variant="primary" size="lg" onClick={onOpenLogin} className="mt-2">
              <LogIn className="w-4 h-4" />
              {isExpired ? "重新登录 UU 远程" : "登录 UU 远程"}
            </UUButton>
          </div>
        </div>
      ) : (
        <section className="uu-panel overflow-hidden">
          <div className="toolbar">
            <div className="toolbar-group">
              <div className="search-field">
                <Search />
                <UUInput
                  value={query}
                  onChange={(event) => setQuery(event.target.value)}
                  placeholder="搜索名称、设备 ID 或版本"
                  aria-label="搜索设备"
                />
              </div>
              <UUSegmented
                value={filter}
                onValueChange={setFilter}
                options={[
                  { value: "all", label: `全部 ${devices.length}` },
                  { value: "online", label: `在线 ${onlineCount}` },
                  { value: "offline", label: `离线 ${offlineCount}` },
                ]}
              />
            </div>
            <span className="section-note">
              {onlineCount} / {devices.length} 在线
            </span>
          </div>

          <div className="device-list">
            <table className="data-table device-table" aria-labelledby="devices-title">
              <thead>
                <tr>
                  <th scope="col">设备</th>
                  <th scope="col">平台与版本</th>
                  <th scope="col">状态与隧道</th>
                  <th scope="col">操作</th>
                </tr>
              </thead>
              <tbody>
                {filtered.map((device) => {
                  const online = device.status?.toUpperCase() === "CONNECTED";
                  const linkedTunnel = device.is_current
                    ? activeServe
                    : activeTunnels.find((t) => t.device_id === device.device_id);
                  const pathMeta = linkedTunnel
                    ? pathModeMeta(linkedTunnel.path_mode, linkedTunnel.transport)
                    : null;

                  return (
                    <tr
                      className={`device-row ${online ? "is-online" : ""}`}
                      key={device.device_id}
                    >
                      <td>
                        <div className="device-main">
                          <div className="device-icon-box">
                            {device.platform === 4 ? (
                              <Laptop className="w-4 h-4" />
                            ) : (
                              <Monitor className="w-4 h-4" />
                            )}
                          </div>
                          <div className="device-copy">
                            <div className="device-name">
                              <span>{device.alias || "未命名设备"}</span>
                              {device.is_current && (
                                <span className="device-current-label">本机</span>
                              )}
                            </div>
                            <div className="device-id-line">
                              <span>{device.device_id}</span>
                              <button
                                type="button"
                                onClick={() => void handleCopyID(device.device_id)}
                                title="复制设备 ID"
                                aria-label={`复制 ${device.alias} 的设备 ID`}
                              >
                                <Copy />
                              </button>
                            </div>
                          </div>
                        </div>
                      </td>
                      <td>
                        <div className="device-platform">
                          {platformName(device.platform)}
                          <span>v{device.version_name || "未知"}</span>
                        </div>
                      </td>
                      <td>
                        <div className="device-status-col">
                          <span
                            className={`uu-status-tag ${online ? "uu-status-tag--success" : ""}`}
                          >
                            <span className={`state-dot ${online ? "is-live" : "state-stopped"}`} />
                            {online ? "在线" : "离线"}
                          </span>
                          {linkedTunnel && pathMeta && (
                            <span className="device-link-meta">
                              {device.is_current
                                ? "被控服务中"
                                : `已连 · ${pathMeta.label} · ${linkedTunnel.rules?.length || 0} 端口`}
                            </span>
                          )}
                        </div>
                      </td>
                      <td>
                        <div className="device-actions">
                          {linkedTunnel && (
                            <>
                              <UUButton variant="ghost" size="sm" onClick={onNavigateOverview}>
                                <ArrowUpRight className="w-3.5 h-3.5" />
                                详情
                              </UUButton>
                              <UUButton
                                variant="danger"
                                size="sm"
                                onClick={() => void onStopTunnel(linkedTunnel.id, false)}
                              >
                                <Square className="w-3 h-3 fill-current" />
                                断开
                              </UUButton>
                            </>
                          )}
                          {device.is_current ? (
                            !linkedTunnel && (
                              <UUButton
                                variant="secondary"
                                size="sm"
                                onClick={() =>
                                  void onStartTunnel({ kind: "serve", use_config_mappings: true })
                                }
                              >
                                <Server className="w-3.5 h-3.5" />
                                启动被控
                              </UUButton>
                            )
                          ) : (
                            <UUButton
                              variant={online && !linkedTunnel ? "primary" : "secondary"}
                              size="sm"
                              onClick={() => onConnectDevice(device)}
                            >
                              <Cable className="w-3.5 h-3.5" />
                              {linkedTunnel ? "新建连接" : "连接"}
                            </UUButton>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {filtered.length === 0 && (
            <div className="empty-state">
              <h3>没有匹配的设备</h3>
              <p>尝试调整搜索关键词或状态筛选条件。</p>
            </div>
          )}
        </section>
      )}
    </div>
  );
}
