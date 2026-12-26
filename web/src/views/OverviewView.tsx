import {
  ArrowDownUp,
  ArrowRight,
  Cable,
  ChevronRight,
  Copy,
  ExternalLink,
  Laptop,
  Network,
  Play,
  Radio,
  RotateCw,
  Server,
  Square,
  Terminal,
  Trash2,
} from "lucide-react";
import type {
  AccountInfo,
  BackendNode,
  DashboardStatus,
  DeviceInfo,
  LogEntry,
  ManagedTunnel,
  NavTab,
  StartTunnelRequest,
} from "@/types/uulink";
import { displayBackendHost } from "@/lib/backends";
import {
  copyToClipboard,
  formatBytes,
  formatConnectID,
  formatRTT,
  formatRate,
  formatRelativeTime,
  formatTimeClock,
  formatUptime,
  isActiveTunnel,
  isLikelyHttpPort,
  localEndpointUrl,
  pathModeMeta,
  platformName,
  tunnelKindLabel,
  tunnelStatusMeta,
} from "@/lib/format";
import { UUButton, toast } from "@/components/ui/Primitives";

interface OverviewViewProps {
  status: DashboardStatus | null;
  account: AccountInfo | null;
  devices: DeviceInfo[];
  tunnels: ManagedTunnel[];
  logs: LogEntry[];
  activeBackend: BackendNode;
  onNavigate: (tab: NavTab) => void;
  onOpenLogin: () => void;
  onOpenConnect: (device: DeviceInfo | null) => void;
  onOpenBackends: () => void;
  onStartTunnel: (req: StartTunnelRequest) => Promise<void>;
  onStopTunnel: (id: string, remove?: boolean) => Promise<void>;
  onRestartTunnel: (id: string) => Promise<void>;
  onInspectLogs: (keyword: string) => void;
}

export function OverviewView({
  status,
  account,
  devices,
  tunnels,
  logs,
  activeBackend,
  onNavigate,
  onOpenLogin,
  onOpenConnect,
  onOpenBackends,
  onStartTunnel,
  onStopTunnel,
  onRestartTunnel,
  onInspectLogs,
}: OverviewViewProps) {
  const onlineDevices = devices.filter(
    (device) => device.status?.toUpperCase() === "CONNECTED",
  ).length;
  const activeTunnels = tunnels.filter(isActiveTunnel);
  const activeServeTunnel = activeTunnels.find((tunnel) => tunnel.kind === "serve");
  const directCount = activeTunnels.filter((tunnel) => tunnel.path_mode === "direct").length;
  const relayCount = activeTunnels.filter((tunnel) => tunnel.path_mode === "relay").length;
  const totalForwardedPorts = activeTunnels.reduce(
    (sum, tunnel) => sum + (tunnel.rules?.length || 0),
    0,
  );
  const totalActiveStreams = activeTunnels.reduce(
    (sum, tunnel) => sum + (tunnel.active_streams || 0),
    0,
  );
  const totalRateBps = activeTunnels.reduce(
    (sum, tunnel) => sum + (tunnel.tx_bps || 0) + (tunnel.rx_bps || 0),
    0,
  );
  const totalBytes = activeTunnels.reduce(
    (sum, tunnel) => sum + (tunnel.bytes_sent || 0) + (tunnel.bytes_received || 0),
    0,
  );
  const recentLogs = logs.slice(-14).reverse();

  const handleCopy = async (label: string, value?: string) => {
    if (!value) return;
    if (await copyToClipboard(value)) {
      toast.success({ title: `已复制${label}`, description: value });
    }
  };

  const handleQuickServe = async () => {
    if (activeServeTunnel) {
      await onStopTunnel(activeServeTunnel.id, false);
      return;
    }
    if (!account?.logged_in) {
      toast.info({
        title: "需要先登录 UU 远程账号",
        description: "登录后才能启动同账号被控服务。",
      });
      onOpenLogin();
      return;
    }
    await onStartTunnel({
      kind: "serve",
      use_config_mappings: true,
    });
  };

  const tunnelBreakdown =
    activeTunnels.length === 0
      ? `共 ${tunnels.length} 条记录`
      : `${directCount} 直连 · ${relayCount} 中继`;

  return (
    <div>
      <section className="uu-panel node-hero" aria-label="本机节点概览">
        <div className="node-hero-top">
          <div className="node-hero-main">
            <div className="node-hero-title-row">
              <h1 className="node-hero-title">{status?.hostname || "本机节点"}</h1>
              <span className="node-hero-status">
                <span className={`state-dot ${status ? "is-live" : "is-warning"}`} />
                {status ? "节点在线" : "等待状态"}
              </span>
            </div>

            <div className="node-meta-strip">
              <span className="node-meta-item">
                <span className="node-meta-label">后端</span>
                <button
                  type="button"
                  className="node-copy-inline"
                  onClick={onOpenBackends}
                  title="切换或管理后端节点"
                >
                  <span>
                    {activeBackend.name} ({displayBackendHost(activeBackend.url)})
                  </span>
                </button>
              </span>
              <span className="node-meta-item">
                <span className="node-meta-label">设备 ID</span>
                <button
                  type="button"
                  className="node-copy-inline"
                  onClick={() => void handleCopy("设备 ID", status?.device_id)}
                  title="点击复制设备 ID"
                >
                  <span>{status?.device_id || "未注册"}</span>
                  {status?.device_id && <Copy />}
                </button>
              </span>
              <span className="node-meta-item">
                <span className="node-meta-label">账号</span>
                <span>
                  {account?.valid ? account.nickname || account.user_id || "已登录" : "未登录"}
                </span>
              </span>
              <span className="node-meta-item">
                <span className="node-meta-label">平台</span>
                <span>
                  {platformName(status?.platform)}
                  {status?.goos ? ` ${status.goos}/${status.goarch}` : ""}
                </span>
              </span>
              <span className="node-meta-item">
                <span className="node-meta-label">运行</span>
                <span className="font-mono-code">{formatUptime(status?.uptime_seconds || 0)}</span>
              </span>
              <span className="node-meta-item">
                <span className="node-meta-label">入站</span>
                <span>{status?.allow_lan ? "允许局域网目标" : "仅本机回环"}</span>
              </span>
            </div>
          </div>

          <div className="node-hero-actions">
            <UUButton variant="primary" size="lg" onClick={() => onOpenConnect(null)}>
              <Cable className="w-4 h-4" />
              连接远程设备
            </UUButton>
            <UUButton
              variant={activeServeTunnel ? "outline" : "secondary"}
              size="lg"
              onClick={() => void handleQuickServe()}
            >
              {activeServeTunnel ? (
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
          </div>
        </div>

        <div className="kpi-strip">
          <div className="kpi-cell">
            <span className="kpi-label">
              <span>活跃隧道</span>
              <Radio className="w-4 h-4 text-[var(--uu-accent-text)]" />
            </span>
            <div className="kpi-value">{activeTunnels.length}</div>
            <div className="kpi-sub">{tunnelBreakdown}</div>
          </div>

          <div className="kpi-cell">
            <span className="kpi-label">
              <span>实时吞吐</span>
              <ArrowDownUp className="w-4 h-4 text-[var(--uu-accent-text)]" />
            </span>
            <div className="kpi-value">{formatRate(totalRateBps)}</div>
            <div className="kpi-sub">
              累计 {formatBytes(totalBytes)} · {totalActiveStreams} 条活跃流
            </div>
          </div>

          <button
            type="button"
            className="kpi-cell kpi-cell--clickable"
            onClick={() => onNavigate("devices")}
          >
            <span className="kpi-label">
              <span>在线设备</span>
              <Laptop className="w-4 h-4 text-[var(--uu-accent-text)]" />
            </span>
            <div className="kpi-value">
              {onlineDevices}/{devices.length}
            </div>
            <div className="kpi-sub">{account?.valid ? "查看同账号主机" : "登录后同步设备"}</div>
          </button>

          <button
            type="button"
            className="kpi-cell kpi-cell--clickable"
            onClick={() => onNavigate("mappings")}
          >
            <span className="kpi-label">
              <span>转发端口</span>
              <Network className="w-4 h-4 text-[var(--uu-accent-text)]" />
            </span>
            <div className="kpi-value">{totalForwardedPorts}</div>
            <div className="kpi-sub">已配置 {status?.mappings_count ?? 0} 条规则</div>
          </button>
        </div>
      </section>

      <div className="overview-grid">
        <section
          className="uu-panel overview-panel overflow-hidden"
          aria-labelledby="active-tunnels-title"
        >
          <div className="panel-head">
            <div>
              <h2 id="active-tunnels-title">活动隧道</h2>
              <p>实时链路状态、吞吐统计与可复制本地入口</p>
            </div>
            <span className="section-note">{activeTunnels.length} 运行中</span>
          </div>

          {tunnels.length === 0 ? (
            <div className="empty-state flex-1">
              <div className="empty-state-icon">
                <Cable className="w-5 h-5" />
              </div>
              <h3>当前没有活动隧道</h3>
              <p>连接同账号设备，或前往远程协助发起临时转发。</p>
              <div className="flex flex-wrap gap-2 mt-2">
                <UUButton variant="primary" size="sm" onClick={() => onOpenConnect(null)}>
                  <Play className="w-3.5 h-3.5" />
                  新建设备连接
                </UUButton>
                <UUButton variant="secondary" size="sm" onClick={() => onNavigate("share")}>
                  前往远程协助
                </UUButton>
              </div>
            </div>
          ) : (
            <div>
              {tunnels.map((tunnel) => {
                const statusMeta = tunnelStatusMeta(tunnel.status);
                const pathMeta = pathModeMeta(tunnel.path_mode, tunnel.transport);
                const rttText = formatRTT(tunnel.rtt_ms);
                const isActive = isActiveTunnel(tunnel);
                const rules = tunnel.rules || [];
                const visibleRules = rules.slice(0, 3);
                const hasQUIC = tunnel.session_stats?.some(
                  (session) => session.tcp_protocol === "quic",
                );
                const logKeyword = tunnel.device_id || tunnel.share_id || tunnel.id;

                return (
                  <article key={tunnel.id} className="tunnel-item">
                    <div className="tunnel-item-head">
                      <div className="tunnel-item-title-wrap">
                        <div className="tunnel-item-title">
                          <span className={`state-dot state-${tunnel.status}`} />
                          <span>{tunnel.label}</span>
                          <span className={`uu-status-tag uu-status-tag--${statusMeta.tone}`}>
                            {statusMeta.label}
                          </span>
                          {isActive && (
                            <span className={`uu-status-tag uu-status-tag--${pathMeta.tone}`}>
                              {pathMeta.label}
                              {rttText ? ` · ${rttText}` : ""}
                            </span>
                          )}
                        </div>
                        <div className="tunnel-item-sub">
                          <span>{tunnelKindLabel(tunnel.kind)}</span>
                          {tunnel.official && <span>UU 官方协议</span>}
                          {tunnel.device_id && (
                            <span className="font-mono-code">{tunnel.device_id}</span>
                          )}
                          <span>{formatRelativeTime(tunnel.started_at)}启动</span>
                          {tunnel.restarts > 0 && <span>重启 {tunnel.restarts} 次</span>}
                        </div>
                      </div>

                      <div className="tunnel-item-actions">
                        <UUButton
                          variant="ghost"
                          size="sm"
                          title="过滤此隧道日志"
                          onClick={() => onInspectLogs(logKeyword)}
                        >
                          <Terminal className="w-3.5 h-3.5" />
                          日志
                        </UUButton>
                        <UUButton
                          variant="secondary"
                          size="sm"
                          title="重启隧道"
                          onClick={() => void onRestartTunnel(tunnel.id)}
                        >
                          <RotateCw className="w-3.5 h-3.5" />
                          重启
                        </UUButton>
                        {isActive ? (
                          <UUButton
                            variant="danger"
                            size="sm"
                            onClick={() => void onStopTunnel(tunnel.id, false)}
                          >
                            <Square className="w-3 h-3 fill-current" />
                            停止
                          </UUButton>
                        ) : (
                          <UUButton
                            variant="ghost"
                            size="sm"
                            onClick={() => void onStopTunnel(tunnel.id, true)}
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                            移除
                          </UUButton>
                        )}
                      </div>
                    </div>

                    {isActive && (
                      <div className="tunnel-telemetry-line">
                        <span>
                          活跃流 {tunnel.active_streams ?? 0}
                          {typeof tunnel.total_streams === "number"
                            ? ` (总 ${tunnel.total_streams})`
                            : ""}
                        </span>
                        <span>
                          ↑ {formatRate(tunnel.tx_bps)} · ↓ {formatRate(tunnel.rx_bps)}
                        </span>
                        <span>
                          累计{" "}
                          {formatBytes((tunnel.bytes_sent || 0) + (tunnel.bytes_received || 0))}
                        </span>
                        <span>
                          会话 {tunnel.active_sessions ?? "—"}/{tunnel.sessions}
                        </span>
                        {!!tunnel.bond_paths && (
                          <span>
                            聚合 {tunnel.bond_paths} 条路径 · {tunnel.bonded_streams ?? 0} 条流
                          </span>
                        )}
                        {!!tunnel.udp_migrations && (
                          <span>UDP 迁移 {tunnel.udp_migrations} 次</span>
                        )}
                        {!!tunnel.bulk_send_limit_bytes_per_second && (
                          <span>
                            大流量发送上限 {formatRate(tunnel.bulk_send_limit_bytes_per_second)}
                          </span>
                        )}
                      </div>
                    )}

                    {isActive && !!tunnel.session_stats?.length && (
                      <details className="tunnel-session-details">
                        <summary>会话明细</summary>
                        <div
                          className="table-scroll"
                          role="region"
                          aria-label="会话明细"
                          tabIndex={0}
                        >
                          <table className="data-table" aria-label="各会话的传输状态">
                            <thead>
                              <tr>
                                <th scope="col">会话</th>
                                <th scope="col">选中路径（本地 → 对端）</th>
                                <th scope="col">选路依据</th>
                                <th scope="col">活跃流</th>
                                <th scope="col">TCP 承载</th>
                                <th scope="col">平滑 RTT</th>
                                <th scope="col">估计排队</th>
                                <th scope="col">探测超时 / 总数</th>
                                <th scope="col">SCTP 拥塞窗口</th>
                                {hasQUIC && <th scope="col">QUIC 丢包数</th>}
                                {!!tunnel.bond_paths && <th scope="col">聚合收 / 发</th>}
                                <th scope="col">ICE 收 / 发</th>
                              </tr>
                            </thead>
                            <tbody>
                              {tunnel.session_stats.map((session) => (
                                <tr key={session.id}>
                                  <th scope="row">
                                    {session.slot ? `${session.slot} · ` : ""}
                                    {session.id}
                                  </th>
                                  <td>
                                    {session.local_addr ?? "—"} → {session.remote_addr ?? "—"}
                                  </td>
                                  <td>
                                    {session.ice
                                      ? ({
                                          server_requires_relay: "服务端要求中继",
                                          local_relay_policy: "本端要求中继",
                                          direct_checks_failed: "直连检查全部失败",
                                          ice_selected_relay: "ICE 选中中继",
                                          direct: "已直连",
                                          no_selected_pair: "尚未选定路径",
                                        }[session.ice.route] ?? session.ice.route)
                                      : "—"}
                                  </td>
                                  <td>
                                    {session.active_streams}
                                    {session.busy ? " · 繁忙" : ""}
                                  </td>
                                  <td>{session.tcp_protocol?.toUpperCase() ?? "—"}</td>
                                  <td>
                                    {formatRTT(
                                      session.tcp_protocol &&
                                        session[session.tcp_protocol]?.smoothed_rtt_ms,
                                    ) || "—"}
                                  </td>
                                  <td>{formatRTT(session.queue_delay_ms) || "—"}</td>
                                  <td>
                                    {session.probe
                                      ? `${session.probe.timeouts} / ${session.probe.samples}`
                                      : "—"}
                                  </td>
                                  <td>
                                    {session.tcp_protocol === "sctp" && session.sctp
                                      ? formatBytes(session.sctp.congestion_window_bytes)
                                      : "—"}
                                  </td>
                                  {hasQUIC && (
                                    <td>
                                      {session.tcp_protocol === "quic"
                                        ? (session.quic?.packets_lost ?? "—")
                                        : "—"}
                                    </td>
                                  )}
                                  {!!tunnel.bond_paths && (
                                    <td>
                                      {formatBytes(session.bond_bytes_received)} /{" "}
                                      {formatBytes(session.bond_bytes_sent)}
                                    </td>
                                  )}
                                  <td>
                                    {formatBytes(session.bytes_received ?? 0)} /{" "}
                                    {formatBytes(session.bytes_sent ?? 0)}
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        </div>
                      </details>
                    )}

                    <div className="tunnel-routes">
                      {visibleRules.map((rule) => {
                        const localAddr = `${rule.LocalHost}:${rule.LocalPort}`;
                        const remoteAddr = `${rule.TargetHost}:${rule.TargetPort}`;
                        return (
                          <div className="endpoint-chip" key={rule.ID}>
                            <button
                              type="button"
                              className="endpoint-chip-copy"
                              onClick={() => void handleCopy("本地监听地址", localAddr)}
                              title={`点击复制 ${localAddr}`}
                            >
                              <span>{localAddr}</span>
                              <Copy className="w-3 h-3 opacity-70" />
                            </button>
                            <ArrowRight className="w-3 h-3 endpoint-chip-arrow" />
                            <span className="endpoint-chip-target">{remoteAddr}</span>
                            {isLikelyHttpPort(rule.LocalPort) && (
                              <a
                                href={localEndpointUrl(rule.LocalHost, rule.LocalPort)}
                                target="_blank"
                                rel="noreferrer"
                                className="endpoint-chip-open"
                                title={`在浏览器中打开 ${localEndpointUrl(rule.LocalHost, rule.LocalPort)}`}
                                aria-label={`在浏览器中打开 ${localAddr}`}
                              >
                                <ExternalLink className="w-3 h-3" />
                              </a>
                            )}
                          </div>
                        );
                      })}

                      {tunnel.share_id && (
                        <div className="endpoint-chip">
                          <button
                            type="button"
                            className="endpoint-chip-copy"
                            onClick={() => void handleCopy("协助 ID", tunnel.share_id)}
                          >
                            <span>协助 ID {formatConnectID(tunnel.share_id)}</span>
                            <Copy className="w-3 h-3 opacity-70" />
                          </button>
                        </div>
                      )}

                      {(tunnel.share_code || tunnel.custom_code) && (
                        <div className="endpoint-chip">
                          <button
                            type="button"
                            className="endpoint-chip-copy"
                            onClick={() =>
                              void handleCopy("验证码", tunnel.share_code || tunnel.custom_code)
                            }
                          >
                            <span>验证码 {tunnel.share_code || tunnel.custom_code}</span>
                            <Copy className="w-3 h-3 opacity-70" />
                          </button>
                        </div>
                      )}

                      {rules.length === 0 && !tunnel.share_id && (
                        <span className="text-[13px] text-[var(--uu-text-muted)]">
                          按对端请求动态转发
                        </span>
                      )}
                    </div>

                    {tunnel.last_error && (
                      <div className="tunnel-error-banner">{tunnel.last_error}</div>
                    )}

                    {(rules.length > 3 || tunnel.local_addr || tunnel.lan_discovery) && (
                      <div className="tunnel-details-wrap">
                        <details className="uu-disclosure">
                          <summary>
                            <ChevronRight className="uu-disclosure-chevron" />
                            <span>
                              连接详情
                              {rules.length > 3 ? `与全部 ${rules.length} 条端口映射` : ""}
                            </span>
                            {tunnel.lan_discovery && (
                              <span className="uu-disclosure-meta">LAN 广播已开启</span>
                            )}
                          </summary>
                          <div className="uu-disclosure-body">
                            {rules.length > 3 && (
                              <div className="tunnel-routes">
                                {rules.slice(3).map((rule) => {
                                  const localAddr = `${rule.LocalHost}:${rule.LocalPort}`;
                                  return (
                                    <div className="endpoint-chip" key={rule.ID}>
                                      <button
                                        type="button"
                                        className="endpoint-chip-copy"
                                        onClick={() => void handleCopy("本地监听地址", localAddr)}
                                      >
                                        <span>{localAddr}</span>
                                        <Copy className="w-3 h-3 opacity-70" />
                                      </button>
                                      <ArrowRight className="w-3 h-3 endpoint-chip-arrow" />
                                      <span className="endpoint-chip-target">
                                        {rule.TargetHost}:{rule.TargetPort}
                                      </span>
                                    </div>
                                  );
                                })}
                              </div>
                            )}
                            <div className="tunnel-kv-grid">
                              {tunnel.local_addr && (
                                <div className="tunnel-kv-item">
                                  <span className="tunnel-kv-label">本端 ICE 候选</span>
                                  <span className="tunnel-kv-value">{tunnel.local_addr}</span>
                                </div>
                              )}
                              {tunnel.remote_addr && (
                                <div className="tunnel-kv-item">
                                  <span className="tunnel-kv-label">对端 ICE 候选</span>
                                  <span className="tunnel-kv-value">{tunnel.remote_addr}</span>
                                </div>
                              )}
                              <div className="tunnel-kv-item">
                                <span className="tunnel-kv-label">传输策略</span>
                                <span className="tunnel-kv-value">
                                  {tunnel.transport === "relay"
                                    ? "强制 TURN 中继"
                                    : "自动 P2P 优先"}
                                </span>
                              </div>
                              <div className="tunnel-kv-item">
                                <span className="tunnel-kv-label">累计收 / 发</span>
                                <span className="tunnel-kv-value">
                                  ↓ {formatBytes(tunnel.bytes_received)} / ↑{" "}
                                  {formatBytes(tunnel.bytes_sent)}
                                </span>
                              </div>
                              {tunnel.lan_discovery && (
                                <div className="tunnel-kv-item">
                                  <span className="tunnel-kv-label">Minecraft 局域网广播</span>
                                  <span className="tunnel-kv-value">
                                    {tunnel.lan_motd || "默认房间名"}
                                  </span>
                                </div>
                              )}
                            </div>
                          </div>
                        </details>
                      </div>
                    )}
                  </article>
                );
              })}
            </div>
          )}
        </section>

        <section
          className="uu-panel overview-panel overflow-hidden"
          aria-labelledby="runtime-events-title"
        >
          <div className="panel-head">
            <div>
              <h2 id="runtime-events-title">实时运行事件</h2>
              <p>ICE 协商、会话池扩容与端口转发日志</p>
            </div>
            <button type="button" className="text-action" onClick={() => onNavigate("logs")}>
              完整日志
              <ArrowRight />
            </button>
          </div>

          <div className="mini-console-body">
            {recentLogs.length === 0 ? (
              <div className="log-empty">等待运行时事件输出…</div>
            ) : (
              recentLogs.map((entry) => (
                <div className="log-line" key={entry.id}>
                  <span className="log-time">{formatTimeClock(entry.timestamp)}</span>
                  <span className="log-level" data-level={entry.level}>
                    {entry.level}
                  </span>
                  <span className="log-message">{entry.message}</span>
                </div>
              ))
            )}
          </div>
        </section>
      </div>
    </div>
  );
}
