import { useEffect, useMemo, useState } from "react";
import {
  AlertTriangle,
  ArrowRight,
  Check,
  Copy,
  Gamepad2,
  Globe,
  Layers,
  Monitor,
  Pencil,
  Plus,
  RotateCcw,
  Save,
  Terminal,
  Trash2,
  X,
} from "lucide-react";
import type { ConfigPayload, ConfigUpdate, PortMapping } from "@/types/uulink";
import { copyToClipboard } from "@/lib/format";
import {
  UUButton,
  UUDialog,
  UUInput,
  UUSegmented,
  UUSwitch,
  toast,
} from "@/components/ui/Primitives";

interface MappingsViewProps {
  config: ConfigPayload | null;
  onSaveConfig: (changes: ConfigUpdate) => Promise<void>;
  onDirtyChange?: (dirty: boolean) => void;
}

const PRESETS: {
  name: string;
  desc: string;
  icon: React.ReactNode;
  mapping: PortMapping;
}[] = [
  {
    name: "Windows RDP",
    desc: "13389 → 3389",
    icon: <Monitor className="w-4 h-4 text-[var(--uu-accent-text)]" />,
    mapping: {
      local_host: "127.0.0.1",
      local_port: 13389,
      remote_host: "127.0.0.1",
      remote_port: 3389,
    },
  },
  {
    name: "SSH 终端",
    desc: "2222 → 22",
    icon: <Terminal className="w-4 h-4 text-[var(--uu-signal-text)]" />,
    mapping: {
      local_host: "127.0.0.1",
      local_port: 2222,
      remote_host: "127.0.0.1",
      remote_port: 22,
    },
  },
  {
    name: "Minecraft",
    desc: "0.0.0.0:25565 → 25565",
    icon: <Gamepad2 className="w-4 h-4 text-[var(--uu-warning-text)]" />,
    mapping: {
      local_host: "0.0.0.0",
      local_port: 25565,
      remote_host: "127.0.0.1",
      remote_port: 25565,
    },
  },
  {
    name: "Web / NAS",
    desc: "18080 → 8080",
    icon: <Globe className="w-4 h-4 text-[var(--uu-accent-text)]" />,
    mapping: {
      local_host: "127.0.0.1",
      local_port: 18080,
      remote_host: "127.0.0.1",
      remote_port: 8080,
    },
  },
  {
    name: "端口段",
    desc: "9000-9005 → 8000-8005",
    icon: <Layers className="w-4 h-4 text-[var(--uu-text-secondary)]" />,
    mapping: {
      local_host: "127.0.0.1",
      local_port: "9000-9005",
      remote_host: "127.0.0.1",
      remote_port: "8000-8005",
    },
  },
];

function mappingEndpoints(mapping: PortMapping): {
  local: string;
  remote: string;
  localKey: string;
} {
  const localHost = mapping.local_host || "127.0.0.1";
  const remoteHost = mapping.remote_host || "127.0.0.1";
  const protocol = mapping.protocol ?? "tcp";

  if (mapping.range) {
    const [localRange, remoteRange] = mapping.range.split(":");
    return {
      local: `${localHost}:${localRange || mapping.range}`,
      remote: remoteRange ? `${remoteHost}:${remoteRange}` : remoteHost,
      localKey: `${protocol}/${localHost}:${localRange || mapping.range}`,
    };
  }

  return {
    local: `${localHost}:${String(mapping.local_port ?? "")}`,
    remote: `${remoteHost}:${String(mapping.remote_port ?? "")}`,
    localKey: `${protocol}/${localHost}:${mapping.local_port ?? ""}`,
  };
}

export function MappingsView({ config, onSaveConfig, onDirtyChange }: MappingsViewProps) {
  const [mappings, setMappings] = useState<PortMapping[]>([]);
  const [allowLan, setAllowLan] = useState(false);
  const [allowedPorts, setAllowedPorts] = useState<number[] | null>(null);
  const [portInput, setPortInput] = useState("");
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);

  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingIndex, setEditingIndex] = useState<number | null>(null);
  const [ruleMode, setRuleMode] = useState<"single" | "range">("single");
  const [localHost, setLocalHost] = useState("127.0.0.1");
  const [localPort, setLocalPort] = useState("18080");
  const [remoteHost, setRemoteHost] = useState("127.0.0.1");
  const [remotePort, setRemotePort] = useState("8080");
  const [compactRange, setCompactRange] = useState("9000-9005:8000-8005");
  const [ruleId, setRuleId] = useState("");
  const [protocol, setProtocol] = useState<"tcp" | "udp">("tcp");
  const [sessionSlot, setSessionSlot] = useState("");

  const resetFromConfig = (source: ConfigPayload | null) => {
    if (!source) return;
    setMappings(source.mappings || []);
    setAllowLan(Boolean(source.allow_lan));
    setAllowedPorts(source.allowed_ports ?? null);
    setDirty(false);
  };

  useEffect(() => {
    resetFromConfig(config);
  }, [config]);

  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const duplicateLocalKeys = useMemo(() => {
    const counts = new Map<string, number>();
    for (const m of mappings) {
      const key = mappingEndpoints(m).localKey;
      if (key) counts.set(key, (counts.get(key) || 0) + 1);
    }
    return new Set(
      Array.from(counts.entries())
        .filter(([, count]) => count > 1)
        .map(([key]) => key),
    );
  }, [mappings]);

  const openCreateDialog = () => {
    setEditingIndex(null);
    setProtocol("tcp");
    setSessionSlot("");
    setRuleMode("single");
    setLocalHost("127.0.0.1");
    setLocalPort("18080");
    setRemoteHost("127.0.0.1");
    setRemotePort("8080");
    setCompactRange("9000-9005:8000-8005");
    setRuleId("");
    setDialogOpen(true);
  };

  const openEditDialog = (index: number) => {
    const target = mappings[index];
    if (!target) return;
    setProtocol(target.protocol ?? "tcp");
    setSessionSlot(target.session_slot ? String(target.session_slot) : "");
    setEditingIndex(index);
    if (target.range) {
      setRuleMode("range");
      setCompactRange(target.range);
    } else {
      setRuleMode("single");
      setLocalPort(String(target.local_port ?? ""));
      setRemotePort(String(target.remote_port ?? ""));
      setRuleId(target.rule_id || "");
    }
    setLocalHost(target.local_host || "127.0.0.1");
    setRemoteHost(target.remote_host || "127.0.0.1");
    setDialogOpen(true);
  };

  const upsertMapping = (mapping: PortMapping) => {
    if (editingIndex !== null) {
      setMappings((prev) => prev.map((item, idx) => (idx === editingIndex ? mapping : item)));
    } else {
      setMappings((prev) => [...prev, mapping]);
    }
    setDirty(true);
  };

  const removeMapping = (index: number) => {
    setMappings((previous) => previous.filter((_, itemIndex) => itemIndex !== index));
    setDirty(true);
  };

  const handleDialogSubmit = () => {
    const slot = Number(sessionSlot);
    const maxSlot = config?.network?.session_limit || 16;
    if (sessionSlot !== "" && (!Number.isInteger(slot) || slot < 1 || slot > maxSlot)) {
      toast.error({ title: `会话编号须为 1 至 ${maxSlot} 的整数` });
      return;
    }
    const transport = { protocol, session_slot: slot || undefined };
    if (ruleMode === "range") {
      if (!compactRange.trim() || !compactRange.includes(":")) {
        toast.error({
          title: "范围格式不正确",
          description: "请使用如 9000-9005:8000-8005 的格式。",
        });
        return;
      }
      upsertMapping({
        ...transport,
        local_host: localHost.trim() || "127.0.0.1",
        remote_host: remoteHost.trim() || "127.0.0.1",
        range: compactRange.trim(),
      });
    } else {
      const localPortValue = localPort.trim();
      const remotePortValue = remotePort.trim();
      if (!localPortValue || !remotePortValue) {
        toast.error({ title: "请填写本地端口与远端端口" });
        return;
      }
      upsertMapping({
        ...transport,
        rule_id: ruleId.trim() || undefined,
        local_host: localHost.trim() || "127.0.0.1",
        local_port: /^\d+$/.test(localPortValue) ? Number(localPortValue) : localPortValue,
        remote_host: remoteHost.trim() || "127.0.0.1",
        remote_port: /^\d+$/.test(remotePortValue) ? Number(remotePortValue) : remotePortValue,
      });
    }
    setDialogOpen(false);
    setEditingIndex(null);
    setRuleId("");
  };

  const handleAddAllowedPort = () => {
    const port = Number(portInput.trim());
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      toast.error({ title: "端口号必须在 1 至 65535 之间" });
      return;
    }
    setAllowedPorts((previous) => {
      const next = previous ? [...previous] : [];
      if (!next.includes(port)) {
        next.push(port);
        next.sort((left, right) => left - right);
      }
      return next;
    });
    setPortInput("");
    setDirty(true);
  };

  const handleSave = async () => {
    if (!config) return;
    setSaving(true);
    try {
      const changes: ConfigUpdate = {};
      if (mappings !== config.mappings) changes.mappings = mappings;
      if (allowLan !== config.allow_lan) changes.allow_lan = allowLan;
      if (allowedPorts !== config.allowed_ports) changes.allowed_ports = allowedPorts;
      await onSaveConfig(changes);
      setDirty(false);
    } finally {
      setSaving(false);
    }
  };

  return (
    <div>
      <header className="page-head">
        <div className="page-head-copy">
          <h1 className="page-title">端口映射</h1>
          <p className="page-sub">
            管理 config.json 中的双向端口转发规则与入站白名单，保存后对直连与远程协助同时生效。
          </p>
        </div>
        <div className="page-actions">
          <UUButton variant="secondary" onClick={openCreateDialog}>
            <Plus className="w-4 h-4" />
            新增规则
          </UUButton>
          <UUButton
            variant={dirty ? "primary" : "secondary"}
            disabled={!dirty}
            loading={saving}
            onClick={() => void handleSave()}
          >
            <Save className="w-4 h-4" />
            {dirty ? "保存更改" : "已同步"}
          </UUButton>
        </div>
      </header>

      <div className="stack-panels">
        <section className="uu-panel">
          <div className="panel-head">
            <div>
              <h2>快速添加模板</h2>
              <p>点击即可追加常见服务的转发规则</p>
            </div>
          </div>
          <div className="preset-grid">
            {PRESETS.map((preset) => {
              const presetKey = mappingEndpoints(preset.mapping).localKey;
              const alreadyAdded = mappings.some((m) => mappingEndpoints(m).localKey === presetKey);
              return (
                <button
                  key={preset.name}
                  type="button"
                  className="preset-chip"
                  onClick={() => {
                    setMappings((prev) => [...prev, preset.mapping]);
                    setDirty(true);
                    toast.info({
                      title: `已添加 ${preset.name}`,
                      description: "点击“保存更改”写入 config.json。",
                    });
                  }}
                >
                  <div className="preset-chip-head">
                    <span className="inline-flex items-center gap-2">
                      {preset.icon}
                      {preset.name}
                    </span>
                    {alreadyAdded ? (
                      <span className="uu-status-tag uu-status-tag--success">
                        <Check className="w-3 h-3" />
                        已有
                      </span>
                    ) : (
                      <Plus className="w-3.5 h-3.5 text-[var(--uu-text-muted)]" />
                    )}
                  </div>
                  <code>{preset.desc}</code>
                </button>
              );
            })}
          </div>
        </section>

        <section className="uu-panel overflow-hidden" aria-labelledby="mapping-rules-title">
          <div className="panel-head">
            <div>
              <h2 id="mapping-rules-title">转发规则</h2>
              <p>点击本地监听地址可快速复制，支持单端口与端口段编辑</p>
            </div>
            <div className="flex items-center gap-2">
              {duplicateLocalKeys.size > 0 && (
                <span className="uu-status-tag uu-status-tag--warning">
                  <AlertTriangle className="w-3 h-3" />
                  存在重复本地端口
                </span>
              )}
              <span className="section-note">
                {mappings.length} 条{dirty ? " · 未保存" : ""}
              </span>
            </div>
          </div>

          {mappings.length === 0 ? (
            <div className="empty-state">
              <h3>还没有转发规则</h3>
              <p>当前进程只接受对端发起的入站映射。可从上方模板快速添加，或手动新增一条规则。</p>
              <UUButton variant="primary" size="sm" onClick={openCreateDialog} className="mt-1">
                <Plus className="w-3.5 h-3.5" />
                新增规则
              </UUButton>
            </div>
          ) : (
            <div className="table-scroll">
              <table className="data-table">
                <caption className="visually-hidden">端口转发规则</caption>
                <thead>
                  <tr>
                    <th scope="col">本地监听</th>
                    <th scope="col" aria-label="转发方向" />
                    <th scope="col">远端目标</th>
                    <th scope="col">类型</th>
                    <th scope="col">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {mappings.map((mapping, index) => {
                    const endpoints = mappingEndpoints(mapping);
                    const hasConflict = duplicateLocalKeys.has(endpoints.localKey);
                    return (
                      <tr key={`${endpoints.local}-${index}`}>
                        <td>
                          <button
                            type="button"
                            className="endpoint-chip-copy mapping-address"
                            onClick={() =>
                              void copyToClipboard(endpoints.local).then((ok) => {
                                if (ok) {
                                  toast.success({
                                    title: "已复制本地地址",
                                    description: endpoints.local,
                                  });
                                }
                              })
                            }
                            title="点击复制本地监听地址"
                          >
                            <span>{endpoints.local}</span>
                            <Copy className="w-3 h-3 opacity-60" />
                          </button>
                          {mapping.local_host === "0.0.0.0" && (
                            <span className="mapping-note">局域网可见</span>
                          )}
                          {hasConflict && (
                            <span className="uu-status-tag uu-status-tag--warning ml-2">
                              端口冲突
                            </span>
                          )}
                        </td>
                        <td>
                          <ArrowRight className="w-4 h-4 text-[var(--uu-text-muted)]" />
                        </td>
                        <td>
                          <span className="mapping-address">{endpoints.remote}</span>
                          <span className="mapping-note">
                            {(mapping.protocol ?? "tcp").toUpperCase()}
                            {mapping.session_slot ? ` · 会话 ${mapping.session_slot}` : ""}
                          </span>
                          {mapping.rule_id && (
                            <span className="mapping-note">id:{mapping.rule_id}</span>
                          )}
                        </td>
                        <td>
                          {mapping.range || String(mapping.local_port || "").includes("-")
                            ? "端口段"
                            : "单端口"}
                        </td>
                        <td>
                          <div className="row-actions">
                            <button
                              type="button"
                              className="row-action"
                              onClick={() => openEditDialog(index)}
                              title="编辑规则"
                              aria-label={`编辑规则 ${endpoints.local}`}
                            >
                              <Pencil />
                            </button>
                            <button
                              type="button"
                              className="row-action row-action--danger"
                              onClick={() => removeMapping(index)}
                              title="删除规则"
                              aria-label={`删除规则 ${endpoints.local}`}
                            >
                              <Trash2 />
                            </button>
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </section>

        <section className="uu-panel uu-panel-padded" aria-labelledby="inbound-security-title">
          <div className="flex items-start justify-between gap-4 pb-4 border-b border-[var(--uu-border)]">
            <div>
              <h2 id="inbound-security-title" className="m-0 text-[18px] font-semibold">
                入站安全策略
              </h2>
              <p className="mt-1 mb-0 text-[13px] text-[var(--uu-text-muted)]">
                限制对端通过隧道请求本机转发时可以访问的目标主机与端口。
              </p>
            </div>
            <span
              className={`uu-status-tag ${allowLan ? "uu-status-tag--warning" : "uu-status-tag--success"}`}
            >
              {allowLan ? "允许局域网目标" : "仅本机回环"}
            </span>
          </div>

          {allowLan && allowedPorts === null && (
            <div className="uu-callout mt-4">
              <AlertTriangle className="w-4 h-4" />
              <div>
                已开启 <strong>allow_lan</strong>{" "}
                且未设置端口白名单，对端将能通过本机访问内网任意端口。建议在下方添加允许访问的目标端口白名单。
              </div>
            </div>
          )}

          <div className="switch-row">
            <div className="switch-copy">
              <div className="switch-title">
                允许访问非回环 LAN / WAN 目标 <code>allow_lan</code>
              </div>
              <p className="switch-desc">
                默认仅允许 127.0.0.1。开启后建议配合端口白名单缩小暴露面。
              </p>
            </div>
            <UUSwitch
              checked={allowLan}
              onCheckedChange={(value) => {
                setAllowLan(value);
                setDirty(true);
              }}
              ariaLabel="允许访问 LAN/WAN 目标"
            />
          </div>

          <div className="switch-row">
            <div className="switch-copy">
              <div className="switch-title">
                目标端口白名单 <code>allowed_ports</code>
              </div>
              <p className="switch-desc">
                {allowedPorts === null
                  ? "未设置白名单，允许访问被许可主机上的所有端口。"
                  : allowedPorts.length === 0
                    ? "白名单为空，拒绝所有入站目标端口。"
                    : `仅允许访问以下 ${allowedPorts.length} 个目标端口。`}
              </p>

              {(allowedPorts || []).length > 0 && (
                <div className="ports-row">
                  {allowedPorts?.map((port) => (
                    <span className="port-token" key={port}>
                      {port}
                      <button
                        type="button"
                        onClick={() => {
                          setAllowedPorts((previous) =>
                            previous ? previous.filter((item) => item !== port) : null,
                          );
                          setDirty(true);
                        }}
                        title={`移除端口 ${port}`}
                        aria-label={`移除端口 ${port}`}
                      >
                        <X className="w-3 h-3" />
                      </button>
                    </span>
                  ))}
                </div>
              )}

              <div className="ports-input">
                <div className="input-with-action">
                  <UUInput
                    type="number"
                    min={1}
                    max={65535}
                    value={portInput}
                    onChange={(event) => setPortInput(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") {
                        event.preventDefault();
                        handleAddAllowedPort();
                      }
                    }}
                    placeholder="端口号，如 3389"
                    className="font-mono-code"
                    aria-label="白名单端口"
                  />
                  <UUButton variant="secondary" onClick={handleAddAllowedPort}>
                    <Plus className="w-4 h-4" />
                    加入
                  </UUButton>
                </div>
              </div>
            </div>

            {allowedPorts !== null && (
              <button
                type="button"
                className="text-action"
                onClick={() => {
                  setAllowedPorts(null);
                  setDirty(true);
                }}
              >
                清除限制
              </button>
            )}
          </div>
        </section>
      </div>

      {dirty && (
        <div className="dirty-bar" role="status">
          <div className="dirty-bar-copy">
            <span className="state-dot is-warning" />
            <span>端口映射或安全策略有未保存的更改</span>
          </div>
          <div className="dirty-bar-actions">
            <UUButton variant="ghost" size="sm" onClick={() => resetFromConfig(config)}>
              <RotateCcw className="w-3.5 h-3.5" />
              放弃
            </UUButton>
            <UUButton
              variant="primary"
              size="sm"
              loading={saving}
              onClick={() => void handleSave()}
            >
              <Save className="w-3.5 h-3.5" />
              保存更改
            </UUButton>
          </div>
        </div>
      )}

      <UUDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        title={editingIndex !== null ? "编辑转发规则" : "新增转发规则"}
        description="把远端服务映射到本机指定地址与端口。"
      >
        <div className="space-y-4">
          <fieldset className="field">
            <legend className="field-label">传输协议</legend>
            <div className="flex gap-4">
              {(["tcp", "udp"] as const).map((choice) => (
                <label key={choice} className="inline-flex items-center gap-2">
                  <input
                    type="radio"
                    name="mapping-protocol"
                    value={choice}
                    checked={protocol === choice}
                    onChange={() => setProtocol(choice)}
                  />
                  {choice.toUpperCase()}
                </label>
              ))}
            </div>
          </fieldset>
          <div className="field">
            <label className="field-label" htmlFor="mapping-slot">
              指定会话编号
            </label>
            <UUInput
              id="mapping-slot"
              name="session_slot"
              type="number"
              min={1}
              max={config?.network?.session_limit || 16}
              value={sessionSlot}
              onChange={(event) => setSessionSlot(event.target.value)}
              placeholder="自动选择"
            />
          </div>
          <UUSegmented
            value={ruleMode}
            onValueChange={setRuleMode}
            options={[
              { value: "single", label: "单端口或端口段" },
              { value: "range", label: "紧凑范围语法" },
            ]}
          />

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="field">
              <label className="field-label">
                本地监听地址 <code>local_host</code>
              </label>
              <UUInput
                value={localHost}
                onChange={(event) => setLocalHost(event.target.value)}
                placeholder="127.0.0.1 或 0.0.0.0"
                className="font-mono-code"
                aria-label="本地监听地址"
              />
            </div>
            <div className="field">
              <label className="field-label">
                远端目标地址 <code>remote_host</code>
              </label>
              <UUInput
                value={remoteHost}
                onChange={(event) => setRemoteHost(event.target.value)}
                placeholder="127.0.0.1"
                className="font-mono-code"
                aria-label="远端目标地址"
              />
            </div>
          </div>

          {ruleMode === "single" ? (
            <>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="field">
                  <label className="field-label">
                    本地端口 <code>local_port</code>
                  </label>
                  <UUInput
                    value={localPort}
                    onChange={(event) => setLocalPort(event.target.value)}
                    placeholder="18080 或 9000-9005"
                    className="font-mono-code"
                    aria-label="本地端口"
                  />
                </div>
                <div className="field">
                  <label className="field-label">
                    远端目标端口 <code>remote_port</code>
                  </label>
                  <UUInput
                    value={remotePort}
                    onChange={(event) => setRemotePort(event.target.value)}
                    placeholder="8080 或 8000-8005"
                    className="font-mono-code"
                    aria-label="远端目标端口"
                  />
                </div>
              </div>
              <div className="field">
                <label className="field-label">
                  Rule ID <code>可选</code>
                </label>
                <UUInput
                  value={ruleId}
                  onChange={(event) => setRuleId(event.target.value)}
                  placeholder="留空自动生成"
                  className="font-mono-code"
                  aria-label="Rule ID"
                />
              </div>
            </>
          ) : (
            <div className="field">
              <label className="field-label">
                紧凑端口范围 <code>range</code>
              </label>
              <UUInput
                value={compactRange}
                onChange={(event) => setCompactRange(event.target.value)}
                placeholder="7000-7002:6000-6002"
                className="font-mono-code"
                aria-label="紧凑端口范围"
              />
            </div>
          )}

          <div className="flex justify-end gap-2 pt-1">
            <UUButton variant="ghost" onClick={() => setDialogOpen(false)}>
              取消
            </UUButton>
            <UUButton variant="primary" onClick={handleDialogSubmit}>
              {editingIndex !== null ? "更新规则" : "添加规则"}
            </UUButton>
          </div>
        </div>
      </UUDialog>
    </div>
  );
}
