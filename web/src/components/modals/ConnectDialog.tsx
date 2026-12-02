import { useEffect, useState } from "react";
import { Cable, Plus, Trash2 } from "lucide-react";
import type { DeviceInfo, PortMapping, StartTunnelRequest } from "@/types/uulink";
import { UUButton, UUDialog, UUInput, UUSelect, UUSwitch, toast } from "@/components/ui/Primitives";

interface ConnectDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  device: DeviceInfo | null;
  defaultMappings: PortMapping[];
  onStartTunnel: (req: StartTunnelRequest) => Promise<void>;
}

export function ConnectDialog({
  open,
  onOpenChange,
  device,
  defaultMappings,
  onStartTunnel,
}: ConnectDialogProps) {
  const [deviceId, setDeviceId] = useState("");
  const [transport, setTransport] = useState<"auto" | "relay">("auto");
  const [sessions, setSessions] = useState("auto");
  const [official, setOfficial] = useState(false);
  const [lanDiscovery, setLanDiscovery] = useState(false);
  const [lanMotd, setLanMotd] = useState("");
  const [useConfigMappings, setUseConfigMappings] = useState(true);
  const [customMappings, setCustomMappings] = useState<PortMapping[]>([
    { local_host: "127.0.0.1", local_port: 13389, remote_host: "127.0.0.1", remote_port: 3389 },
  ]);
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (open) {
      setDeviceId(device?.device_id ?? "");
      setOfficial(false);
      setUseConfigMappings(defaultMappings.length > 0);
    }
  }, [open, device, defaultMappings.length]);

  const updateMapping = (index: number, patch: PortMapping) => {
    setCustomMappings((current) =>
      current.map((rule, position) => (position === index ? { ...rule, ...patch } : rule)),
    );
  };

  const handleSubmit = async () => {
    if (!deviceId.trim()) {
      toast.error({ title: "请输入目标设备 ID" });
      return;
    }
    setSubmitting(true);
    try {
      await onStartTunnel({
        kind: "connect",
        label: device?.alias ? `设备隧道 · ${device.alias}` : `设备隧道 · ${deviceId.trim()}`,
        device_id: deviceId.trim(),
        transport,
        official,
        sessions: official ? "1" : sessions,
        lan_discovery: lanDiscovery,
        lan_motd: lanMotd.trim() || undefined,
        use_config_mappings: useConfigMappings,
        mappings: useConfigMappings ? undefined : customMappings,
      });
      onOpenChange(false);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <UUDialog
      open={open}
      onOpenChange={onOpenChange}
      title={device ? `连接到 ${device.alias || device.device_id}` : "连接同账号设备"}
      description="通过 UU 远程网络连接目标设备。"
    >
      <div className="space-y-4">
        <div className="field">
          <label className="field-label">
            目标设备 ID <code>-device</code>
          </label>
          <UUInput
            value={deviceId}
            onChange={(e) => setDeviceId(e.target.value)}
            placeholder="例如 aea8842c01f9a002"
            className="font-mono-code"
            aria-label="目标设备 ID"
          />
        </div>

        <label className="inline-flex items-center gap-2">
          <input
            type="checkbox"
            name="official"
            checked={official}
            onChange={(event) => setOfficial(event.target.checked)}
          />
          对端运行 UU 官方客户端（单会话 TCP）
        </label>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="field">
            <label className="field-label">
              传输策略 <code>-transport</code>
            </label>
            <UUSelect
              value={transport}
              onValueChange={setTransport}
              ariaLabel="传输策略"
              options={[
                {
                  value: "auto",
                  label: "Auto (优先 P2P 直连)",
                  description: "打洞失败自动回退 TURN 中继",
                },
                {
                  value: "relay",
                  label: "Relay (强制中继)",
                  description: "仅使用官方 TURN 中继节点",
                },
              ]}
            />
          </div>
          <div className="field">
            <label className="field-label">
              中继并发池 <code>-sessions</code>
            </label>
            <UUSelect
              value={official ? "1" : sessions}
              disabled={official}
              onValueChange={setSessions}
              ariaLabel="中继并发池"
              options={[
                { value: "auto", label: "Auto (智能弹性扩容)" },
                { value: "1", label: "1 条会话 (单通道)" },
                { value: "4", label: "4 条会话 (均衡并发)" },
                { value: "8", label: "8 条会话 (高并发)" },
              ]}
            />
          </div>
        </div>

        <div className="border-t border-[var(--uu-border)] pt-4">
          <div className="flex items-center justify-between gap-3">
            <div>
              <div className="text-[14px] font-medium text-[var(--uu-text)]">
                复用 config.json 端口映射规则
              </div>
              <div className="text-[13px] text-[var(--uu-text-muted)]">
                当前配置包含 {defaultMappings.length} 条映射规则
              </div>
            </div>
            <UUSwitch
              checked={useConfigMappings}
              onCheckedChange={setUseConfigMappings}
              ariaLabel="复用配置文件映射"
            />
          </div>

          {!useConfigMappings && (
            <div className="space-y-2 pt-3">
              <div className="hidden sm:grid sm:grid-cols-[1fr_92px_1fr_92px_32px] gap-1.5 text-[12px] text-[var(--uu-text-muted)] px-0.5">
                <span>本地监听主机</span>
                <span>本地端口</span>
                <span>远端目标主机</span>
                <span>远端端口</span>
                <span />
              </div>
              {customMappings.map((m, idx) => (
                <div
                  key={idx}
                  className="grid grid-cols-1 items-center gap-1.5 sm:grid-cols-[1fr_92px_1fr_92px_32px]"
                >
                  <UUInput
                    value={m.local_host || "127.0.0.1"}
                    onChange={(event) => updateMapping(idx, { local_host: event.target.value })}
                    placeholder="127.0.0.1"
                    className="font-mono-code"
                    aria-label={`第 ${idx + 1} 条映射的本地主机`}
                  />
                  <UUInput
                    type="number"
                    value={String(m.local_port ?? "")}
                    onChange={(event) =>
                      updateMapping(idx, { local_port: Number(event.target.value) })
                    }
                    placeholder="本地端口"
                    className="font-mono-code"
                    aria-label={`第 ${idx + 1} 条映射的本地端口`}
                  />
                  <UUInput
                    value={m.remote_host || "127.0.0.1"}
                    onChange={(event) => updateMapping(idx, { remote_host: event.target.value })}
                    placeholder="127.0.0.1"
                    className="font-mono-code"
                    aria-label={`第 ${idx + 1} 条映射的远端主机`}
                  />
                  <UUInput
                    type="number"
                    value={String(m.remote_port ?? "")}
                    onChange={(event) =>
                      updateMapping(idx, { remote_port: Number(event.target.value) })
                    }
                    placeholder="远端端口"
                    className="font-mono-code"
                    aria-label={`第 ${idx + 1} 条映射的远端端口`}
                  />
                  <button
                    type="button"
                    onClick={() => setCustomMappings(customMappings.filter((_, i) => i !== idx))}
                    className="w-8 h-8 rounded-lg inline-flex items-center justify-center text-[var(--uu-text-muted)] hover:text-[var(--uu-danger)] hover:bg-[var(--uu-danger-soft)] border-0 bg-transparent cursor-pointer"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                  {official && (
                    <label className="field sm:col-span-full">
                      <span className="field-label">官方映射规则 ID</span>
                      <UUInput
                        value={m.rule_id ?? ""}
                        inputMode="numeric"
                        onChange={(event) =>
                          updateMapping(idx, { rule_id: event.target.value || undefined })
                        }
                      />
                    </label>
                  )}
                </div>
              ))}
              <UUButton
                variant="ghost"
                size="sm"
                onClick={() =>
                  setCustomMappings([
                    ...customMappings,
                    {
                      local_host: "127.0.0.1",
                      local_port: 2222,
                      remote_host: "127.0.0.1",
                      remote_port: 22,
                    },
                  ])
                }
              >
                <Plus className="w-3.5 h-3.5" />
                添加一条映射
              </UUButton>
            </div>
          )}
        </div>

        <div className="border-t border-[var(--uu-border)] pt-4">
          <div className="flex items-center justify-between gap-3">
            <div>
              <div className="text-[14px] font-medium text-[var(--uu-text)]">
                Minecraft 局域网广播{" "}
                <code className="font-mono-code text-[13px] text-[var(--uu-text-muted)]">
                  -lan-discovery
                </code>
              </div>
              <div className="text-[13px] text-[var(--uu-text-muted)]">
                将首个转发端口广播为本地局域网联机房间
              </div>
            </div>
            <UUSwitch
              checked={lanDiscovery}
              onCheckedChange={setLanDiscovery}
              ariaLabel="局域网发现广播"
            />
          </div>
          {lanDiscovery && (
            <div className="field mt-3">
              <label className="field-label">房间名称</label>
              <UUInput
                value={lanMotd}
                onChange={(e) => setLanMotd(e.target.value)}
                placeholder="自定义 MOTD（可选）"
                aria-label="Minecraft 房间名称"
              />
            </div>
          )}
        </div>

        <div className="pt-2 flex justify-end gap-2">
          <UUButton variant="ghost" onClick={() => onOpenChange(false)}>
            取消
          </UUButton>
          <UUButton variant="primary" loading={submitting} onClick={handleSubmit}>
            <Cable className="w-4 h-4" />
            立即建立隧道
          </UUButton>
        </div>
      </div>
    </UUDialog>
  );
}
