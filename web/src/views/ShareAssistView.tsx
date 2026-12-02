import { useEffect, useState } from "react";
import QRCode from "qrcode";
import {
  Cable,
  CheckCircle2,
  ChevronRight,
  Copy,
  Dices,
  Globe,
  KeyRound,
  QrCode,
  Search,
  Share2,
  Square,
  Terminal,
  Webhook,
} from "lucide-react";
import type { ApiClient } from "@/lib/api";
import {
  copyToClipboard,
  formatConnectID,
  generateRandomCustomCode,
  isActiveTunnel,
} from "@/lib/format";
import type { AccountInfo, ConfigPayload, ManagedTunnel, StartTunnelRequest } from "@/types/uulink";
import {
  UUButton,
  UUInput,
  UUSelect,
  UUSwitch,
  UUTabs,
  UUTabsPanel,
  toast,
} from "@/components/ui/Primitives";

interface ShareAssistViewProps {
  account: AccountInfo | null;
  config: ConfigPayload | null;
  tunnels: ManagedTunnel[];
  demoMode: boolean;
  client: ApiClient;
  onStartTunnel: (req: StartTunnelRequest) => Promise<void>;
  onStopTunnel: (id: string, remove?: boolean) => Promise<void>;
  onOpenLogin: () => void;
}

interface ParsedProbe {
  ok: boolean;
  controlMode?: string;
  controllable?: boolean;
  message?: string;
  raw: string;
}

function parseProbeResponse(res: Record<string, unknown>): ParsedProbe {
  const raw = JSON.stringify(res, null, 2);
  const data = (typeof res.data === "object" && res.data !== null ? res.data : res) as Record<
    string,
    unknown
  >;
  const code = typeof res.code === "number" ? res.code : 0;
  const controlMode =
    typeof data.control_mode === "string"
      ? data.control_mode
      : typeof data.auth_mode === "string"
        ? data.auth_mode
        : undefined;
  const controllable = typeof data.controllable === "boolean" ? data.controllable : undefined;
  const message = typeof res.msg === "string" ? res.msg : undefined;
  return {
    ok: code === 0,
    controlMode,
    controllable,
    message,
    raw,
  };
}

export function ShareAssistView({
  account,
  config,
  tunnels,
  demoMode,
  client,
  onStartTunnel,
  onStopTunnel,
  onOpenLogin,
}: ShareAssistViewProps) {
  const [authMode, setAuthMode] = useState<"temporary" | "custom" | "both">("custom");
  const [customCode, setCustomCode] = useState(config?.custom_code || "");
  const [useAccount, setUseAccount] = useState(false);
  const [serveSessions, setServeSessions] = useState("auto");
  const [publishUrl, setPublishUrl] = useState("");
  const [publishSecret, setPublishSecret] = useState("");
  const [startingServe, setStartingServe] = useState(false);
  const [showQr, setShowQr] = useState(false);
  const [qrUrl, setQrUrl] = useState("");

  const [joinTab, setJoinTab] = useState<"code" | "remote_url">("code");
  const [joinId, setJoinId] = useState(config?.share_id || "");
  const [joinCode, setJoinCode] = useState(config?.custom_code || config?.share_code || "");
  const [configUrl, setConfigUrl] = useState("");
  const [transport, setTransport] = useState<"auto" | "relay">("auto");
  const [joinSessions, setJoinSessions] = useState("auto");
  const [lanDiscovery, setLanDiscovery] = useState(false);
  const [lanMotd, setLanMotd] = useState("");
  const [joining, setJoining] = useState(false);

  const [probe, setProbe] = useState<ParsedProbe | null>(null);
  const [querying, setQuerying] = useState(false);

  const activeShareServe = tunnels.find(
    (tunnel) => tunnel.kind === "share_serve" && isActiveTunnel(tunnel),
  );

  const displayShareId = activeShareServe?.share_id || config?.share_id;
  const displayCode =
    activeShareServe?.share_code ||
    activeShareServe?.custom_code ||
    config?.custom_code ||
    config?.share_code;

  const cliJoinCommand =
    displayShareId && displayCode
      ? `uulink share join -id ${displayShareId} -code ${displayCode}`
      : "";

  useEffect(() => {
    if (!showQr || !displayShareId || !displayCode) {
      setQrUrl("");
      return;
    }
    let cancelled = false;
    const payload = JSON.stringify({
      share_id: displayShareId,
      share_code: displayCode,
      command: cliJoinCommand,
    });
    void QRCode.toDataURL(payload, {
      width: 200,
      margin: 1,
      color: { dark: "#0f172a", light: "#ffffff" },
    })
      .then((url) => {
        if (!cancelled) setQrUrl(url);
      })
      .catch(() => {
        if (!cancelled) setQrUrl("");
      });
    return () => {
      cancelled = true;
    };
  }, [showQr, displayShareId, displayCode, cliJoinCommand]);

  const handleCopy = async (label: string, value?: string) => {
    if (!value) return;
    if (await copyToClipboard(value)) {
      toast.success({ title: `已复制${label}`, description: value });
    }
  };

  const handleCopyFullInvite = async () => {
    if (!displayShareId || !displayCode) return;
    const text = [
      `uulink 远程协助信息`,
      `协助 ID: ${formatConnectID(displayShareId)} (${displayShareId})`,
      `验证码: ${displayCode}`,
      `CLI 命令: ${cliJoinCommand}`,
    ].join("\n");
    if (await copyToClipboard(text)) {
      toast.success({ title: "已复制完整分享信息", description: "可直接发送给协助伙伴" });
    }
  };

  const handleStartShareServe = async () => {
    setStartingServe(true);
    try {
      await onStartTunnel({
        kind: "share_serve",
        auth_mode: authMode,
        custom: authMode === "custom" || authMode === "both",
        custom_code: authMode === "temporary" ? "" : customCode.trim(),
        use_account: useAccount,
        sessions: serveSessions,
        publish_url: publishUrl.trim() || undefined,
        publish_secret: publishSecret.trim() || undefined,
        use_config_mappings: true,
      });
    } finally {
      setStartingServe(false);
    }
  };

  const handleJoinShare = async () => {
    if (!account?.logged_in) {
      toast.info({
        title: "控制端需要先登录",
        description: "UU 远程服务端限制访客身份加入协助，请先登录账号。",
      });
      onOpenLogin();
      return;
    }

    if (joinTab === "code") {
      if (!joinId.trim() || !joinCode.trim()) {
        toast.error({ title: "请填写完整的连接 ID 与验证码" });
        return;
      }
      setJoining(true);
      try {
        await onStartTunnel({
          kind: "share_join",
          share_id: joinId.replace(/\s+/g, ""),
          share_code: joinCode.trim(),
          transport,
          sessions: joinSessions,
          lan_discovery: lanDiscovery,
          lan_motd: lanMotd.trim() || undefined,
          use_config_mappings: true,
        });
      } finally {
        setJoining(false);
      }
      return;
    }

    if (!configUrl.trim()) {
      toast.error({ title: "请输入远程配置 URL 或本地 JSON 路径" });
      return;
    }
    setJoining(true);
    try {
      await onStartTunnel({
        kind: "connect",
        config_url: configUrl.trim(),
        transport,
        sessions: joinSessions,
        lan_discovery: lanDiscovery,
        lan_motd: lanMotd.trim() || undefined,
      });
    } finally {
      setJoining(false);
    }
  };

  const handleQueryShareInfo = async () => {
    const cleanId = joinId.replace(/\s+/g, "");
    if (!cleanId) {
      toast.error({ title: "请先输入协助连接 ID" });
      return;
    }
    setQuerying(true);
    setProbe(null);
    try {
      if (demoMode) {
        setProbe(
          parseProbeResponse({
            code: 0,
            msg: "ok",
            data: { connect_id: cleanId, control_mode: "custom", controllable: true },
          }),
        );
        return;
      }
      const res = await client.queryShareInfo(cleanId);
      setProbe(parseProbeResponse(res));
    } catch (err) {
      toast.error({
        title: "查询协助信息失败",
        description: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setQuerying(false);
    }
  };

  return (
    <div>
      <header className="page-head">
        <div className="page-head-copy">
          <h1 className="page-title">远程协助</h1>
          <p className="page-sub">
            通过临时码或固定验证码连接任意两台设备，也支持直接加载远程 JSON 分享配置。
          </p>
        </div>
      </header>

      <div className="workbench">
        <section className="uu-panel workbench-card" aria-labelledby="share-serve-title">
          <div className="workbench-head">
            <div>
              <h2 id="share-serve-title">允许协助本机</h2>
              <p>开启协助服务后，对方使用协助 ID 与验证码即可连接。</p>
            </div>
            <span className={`uu-status-tag ${activeShareServe ? "uu-status-tag--success" : ""}`}>
              <span className={`state-dot ${activeShareServe ? "is-live" : "state-stopped"}`} />
              {activeShareServe ? "服务运行中" : "未开启"}
            </span>
          </div>

          <div className="credential-band">
            <div className="credential-grid">
              <div>
                <span className="credential-label">协助 ID</span>
                <div className="credential-value-row">
                  <span className={`credential-value ${displayShareId ? "is-accent" : ""}`}>
                    {formatConnectID(displayShareId)}
                  </span>
                  <button
                    type="button"
                    className="row-action"
                    onClick={() => void handleCopy("协助 ID", displayShareId)}
                    disabled={!displayShareId}
                    title="复制协助 ID"
                    aria-label="复制协助 ID"
                  >
                    <Copy />
                  </button>
                </div>
              </div>
              <div>
                <span className="credential-label">验证码</span>
                <div className="credential-value-row">
                  <span className="credential-value">{displayCode || "--------"}</span>
                  <button
                    type="button"
                    className="row-action"
                    onClick={() => void handleCopy("验证码", displayCode)}
                    disabled={!displayCode}
                    title="复制验证码"
                    aria-label="复制验证码"
                  >
                    <Copy />
                  </button>
                </div>
              </div>
            </div>

            {displayShareId && displayCode && (
              <div className="credential-footer">
                <UUButton variant="secondary" size="sm" onClick={() => void handleCopyFullInvite()}>
                  <Copy className="w-3.5 h-3.5" />
                  复制完整分享文案
                </UUButton>
                <UUButton
                  variant={showQr ? "outline" : "ghost"}
                  size="sm"
                  onClick={() => setShowQr((v) => !v)}
                >
                  <QrCode className="w-3.5 h-3.5" />
                  {showQr ? "收起二维码" : "协助二维码"}
                </UUButton>
              </div>
            )}

            {showQr && qrUrl && (
              <div className="share-qr-box">
                <div className="share-qr-frame">
                  <img src={qrUrl} alt="协助凭证二维码" className="w-full h-full" />
                </div>
                <div className="text-[13px] text-[var(--uu-text-secondary)]">
                  <div className="font-semibold text-[var(--uu-text)] mb-1">扫码获取连接凭证</div>
                  包含当前协助 ID、验证码及对应的{" "}
                  <code className="font-mono-code">uulink share join</code> 命令。
                </div>
              </div>
            )}
          </div>

          {activeShareServe?.share_id && displayCode && (
            <div className="command-bar">
              <code>{cliJoinCommand}</code>
              <UUButton
                variant="ghost"
                size="sm"
                onClick={() => void handleCopy("CLI 命令", cliJoinCommand)}
              >
                <Terminal className="w-3.5 h-3.5" />
                复制命令
              </UUButton>
            </div>
          )}

          <div className="form-grid">
            <div className="field">
              <label className="field-label">
                验证模式 <code>-auth-mode</code>
              </label>
              <UUSelect
                value={authMode}
                onValueChange={setAuthMode}
                ariaLabel="验证模式"
                options={[
                  { value: "custom", label: "固定验证码", description: "重启后保持同一 ID 与密码" },
                  { value: "temporary", label: "临时协助码", description: "每次启动生成一次性码" },
                  { value: "both", label: "固定与临时", description: "两种验证码均可加入" },
                ]}
              />
            </div>
            <div className="field">
              <label className="field-label">
                中继并发池 <code>-sessions</code>
              </label>
              <UUSelect
                value={serveSessions}
                onValueChange={setServeSessions}
                ariaLabel="中继并发池"
                options={[
                  { value: "auto", label: "自动按需扩容" },
                  { value: "1", label: "1 条会话" },
                  { value: "4", label: "4 条会话" },
                  { value: "8", label: "8 条会话" },
                ]}
              />
            </div>
          </div>

          {authMode !== "temporary" && (
            <div className="field mt-4">
              <label className="field-label">自定义验证码</label>
              <div className="input-with-action">
                <UUInput
                  value={customCode}
                  onChange={(event) => setCustomCode(event.target.value)}
                  placeholder="8 至 16 位字母与数字，留空自动生成"
                  className="font-mono-code"
                  aria-label="自定义验证码"
                />
                <UUButton
                  variant="secondary"
                  onClick={() => setCustomCode(generateRandomCustomCode())}
                  title="随机生成验证码"
                >
                  <Dices className="w-4 h-4" />
                  随机
                </UUButton>
              </div>
            </div>
          )}

          <div className="switch-row">
            <div className="switch-copy">
              <div className="switch-title">
                复用已登录设备身份 <code>-account</code>
              </div>
              <p className="switch-desc">关闭时使用独立访客身份，不暴露个人账号信息。</p>
            </div>
            <UUSwitch
              checked={useAccount}
              onCheckedChange={setUseAccount}
              ariaLabel="复用已登录设备身份"
            />
          </div>

          <details className="uu-disclosure mt-3">
            <summary>
              <ChevronRight className="uu-disclosure-chevron" />
              <Webhook className="w-3.5 h-3.5 text-[var(--uu-text-muted)]" />
              <span>Webhook 房间信息推送</span>
              <span className="uu-disclosure-meta">{publishUrl ? "已填写" : "可选"}</span>
            </summary>
            <div className="uu-disclosure-body">
              <div className="form-grid">
                <div className="field">
                  <label className="field-label">推送地址</label>
                  <UUInput
                    value={publishUrl}
                    onChange={(event) => setPublishUrl(event.target.value)}
                    placeholder="https://example.com/sync"
                    aria-label="Webhook 推送地址"
                  />
                </div>
                <div className="field">
                  <label className="field-label">Bearer Secret</label>
                  <UUInput
                    type="password"
                    value={publishSecret}
                    onChange={(event) => setPublishSecret(event.target.value)}
                    placeholder="可选"
                    aria-label="Webhook Bearer Secret"
                  />
                </div>
              </div>
            </div>
          </details>

          <div className="workbench-actions">
            {activeShareServe ? (
              <UUButton
                variant="danger"
                size="lg"
                onClick={() => void onStopTunnel(activeShareServe.id, false)}
              >
                <Square className="w-4 h-4 fill-current" />
                停止协助服务
              </UUButton>
            ) : (
              <UUButton
                variant="primary"
                size="lg"
                loading={startingServe}
                onClick={() => void handleStartShareServe()}
              >
                <Share2 className="w-4 h-4" />
                开启本机协助
              </UUButton>
            )}
          </div>
        </section>

        <section className="uu-panel workbench-card" aria-labelledby="share-join-title">
          <div className="workbench-head">
            <div>
              <h2 id="share-join-title">加入协助</h2>
              <p>输入对方的协助 ID 与验证码，或加载远程 JSON 分享配置。</p>
            </div>
            {!account?.logged_in && (
              <span className="uu-status-tag uu-status-tag--warning">控制端需要登录</span>
            )}
          </div>

          <div className="mt-5">
            <UUTabs
              value={joinTab}
              onValueChange={setJoinTab}
              tabs={[
                { value: "code", label: "协助码加入", icon: <KeyRound className="w-3.5 h-3.5" /> },
                {
                  value: "remote_url",
                  label: "远程配置 URL",
                  icon: <Globe className="w-3.5 h-3.5" />,
                },
              ]}
            >
              <UUTabsPanel value="code">
                <div className="space-y-4 pt-1">
                  <div className="field">
                    <label className="field-label">
                      伙伴协助 ID <code>-id</code>
                    </label>
                    <div className="input-with-action">
                      <UUInput
                        value={joinId}
                        onChange={(event) => setJoinId(event.target.value)}
                        placeholder="9 位连接 ID"
                        className="font-mono-code tracking-wider"
                        aria-label="伙伴协助 ID"
                      />
                      <UUButton
                        variant="secondary"
                        loading={querying}
                        onClick={() => void handleQueryShareInfo()}
                        title="探测对方协助控制模式"
                      >
                        <Search className="w-4 h-4" />
                        探测
                      </UUButton>
                    </div>
                  </div>

                  <div className="field">
                    <label className="field-label">
                      临时或固定验证码 <code>-code</code>
                    </label>
                    <UUInput
                      value={joinCode}
                      onChange={(event) => setJoinCode(event.target.value)}
                      placeholder="8 至 16 位验证码"
                      className="font-mono-code tracking-wider"
                      aria-label="临时或固定验证码"
                    />
                  </div>

                  {probe && (
                    <div className="probe-result">
                      <div className="probe-result-row">
                        <span className="inline-flex items-center gap-1.5 text-[13px] font-medium text-[var(--uu-text)]">
                          <CheckCircle2 className="w-4 h-4 text-[var(--uu-signal-text)]" />
                          {probe.ok ? "探测成功，目标协助节点可达" : probe.message || "探测异常"}
                        </span>
                        <div className="flex flex-wrap gap-1.5">
                          {probe.controlMode && (
                            <span className="uu-status-tag uu-status-tag--info">
                              模式: {probe.controlMode}
                            </span>
                          )}
                          {typeof probe.controllable === "boolean" && (
                            <span
                              className={`uu-status-tag ${probe.controllable ? "uu-status-tag--success" : "uu-status-tag--warning"}`}
                            >
                              {probe.controllable ? "允许被控" : "暂不可控"}
                            </span>
                          )}
                        </div>
                      </div>
                      <details className="uu-disclosure mt-2.5">
                        <summary>
                          <ChevronRight className="uu-disclosure-chevron" />
                          <span>原始响应 JSON</span>
                        </summary>
                        <div className="uu-disclosure-body">
                          <pre className="probe-json">{probe.raw}</pre>
                        </div>
                      </details>
                    </div>
                  )}
                </div>
              </UUTabsPanel>

              <UUTabsPanel value="remote_url">
                <div className="space-y-4 pt-1">
                  <div className="field">
                    <label className="field-label">
                      远程配置地址 <code>-config-url</code>
                    </label>
                    <UUInput
                      value={configUrl}
                      onChange={(event) => setConfigUrl(event.target.value)}
                      placeholder="https://example.com/room.json 或本地路径"
                      className="font-mono-code"
                      aria-label="远程配置地址"
                    />
                  </div>
                  <p className="field-hint">
                    自动读取远端 JSON 中的 share_id、mappings 与 lan_motd 并建立转发，兼容 tslink
                    零配置分发格式。
                  </p>
                </div>
              </UUTabsPanel>
            </UUTabs>
          </div>

          <div className="form-grid">
            <div className="field">
              <label className="field-label">
                传输路径 <code>-transport</code>
              </label>
              <UUSelect
                value={transport}
                onValueChange={setTransport}
                ariaLabel="传输路径"
                options={[
                  { value: "auto", label: "自动，P2P 优先" },
                  { value: "relay", label: "强制 TURN 中继" },
                ]}
              />
            </div>
            <div className="field">
              <label className="field-label">
                并发会话 <code>-sessions</code>
              </label>
              <UUSelect
                value={joinSessions}
                onValueChange={setJoinSessions}
                ariaLabel="并发会话"
                options={[
                  { value: "auto", label: "自动，默认上限 4" },
                  { value: "1", label: "1 条会话" },
                  { value: "4", label: "4 条会话" },
                  { value: "8", label: "8 条会话" },
                ]}
              />
            </div>
          </div>

          <div className="switch-row">
            <div className="switch-copy">
              <div className="switch-title">Minecraft 局域网广播</div>
              <p className="switch-desc">把首个转发端口广播到本地局域网，游戏内可直接发现房间。</p>
            </div>
            <UUSwitch
              checked={lanDiscovery}
              onCheckedChange={setLanDiscovery}
              ariaLabel="开启局域网联机广播"
            />
          </div>

          {lanDiscovery && (
            <div className="field mt-3">
              <label className="field-label">房间名称</label>
              <UUInput
                value={lanMotd}
                onChange={(event) => setLanMotd(event.target.value)}
                placeholder="Minecraft Server via uulink"
                aria-label="Minecraft 房间名称"
              />
            </div>
          )}

          <div className="workbench-actions">
            <UUButton
              variant="primary"
              size="lg"
              loading={joining}
              onClick={() => void handleJoinShare()}
            >
              <Cable className="w-4 h-4" />
              {joinTab === "code" ? "加入协助隧道" : "加载配置并连接"}
            </UUButton>
          </div>
        </section>
      </div>
    </div>
  );
}
