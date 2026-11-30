import { useCallback, useEffect, useState } from 'react';
import {
  AlertTriangle,
  Check,
  Copy,
  Link2,
  Lock,
  Pencil,
  Plus,
  RefreshCw,
  Server,
  Trash2,
  Wifi,
} from 'lucide-react';
import type { BackendNode, BackendProbeResult } from '@/types/uulink';
import { probeBackend } from '@/lib/api';
import {
  buildShareConsoleLink,
  displayBackendHost,
  isMixedContentRisk,
  normalizeBackendUrl,
} from '@/lib/backends';
import { copyToClipboard } from '@/lib/format';
import { UUButton, UUDialog, UUInput, toast } from '@/components/ui/Primitives';

interface BackendsDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  backends: BackendNode[];
  activeId: string;
  initialEditId?: string | null;
  onSelectBackend: (id: string) => void;
  onUpsertBackend: (node: BackendNode, activate?: boolean) => void;
  onDeleteBackend: (id: string) => void;
}

export function BackendsDialog({
  open,
  onOpenChange,
  backends,
  activeId,
  initialEditId,
  onSelectBackend,
  onUpsertBackend,
  onDeleteBackend,
}: BackendsDialogProps) {
  const [probes, setProbes] = useState<Record<string, BackendProbeResult>>({});
  const [probingAll, setProbingAll] = useState(false);

  const [editingId, setEditingId] = useState<string | null>(null);
  const [name, setName] = useState('');
  const [url, setUrl] = useState('');
  const [token, setToken] = useState('');
  const [testingForm, setTestingForm] = useState(false);
  const [formProbe, setFormProbe] = useState<BackendProbeResult | null>(null);

  const probeAllNodes = useCallback(async (nodes: BackendNode[]) => {
    setProbingAll(true);
    setProbes((prev) => {
      const next = { ...prev };
      for (const node of nodes) {
        next[node.id] = { state: 'checking' };
      }
      return next;
    });
    await Promise.all(
      nodes.map(async (node) => {
        const result = await probeBackend(node.url, node.token);
        setProbes((prev) => ({ ...prev, [node.id]: result }));
      }),
    );
    setProbingAll(false);
  }, []);

  const clearForm = () => {
    setEditingId(null);
    setName('');
    setUrl('');
    setToken('');
    setFormProbe(null);
  };

  useEffect(() => {
    if (!open) return;
    void probeAllNodes(backends);
    if (initialEditId) {
      const target = backends.find((b) => b.id === initialEditId);
      if (target) {
        setEditingId(target.id);
        setName(target.name);
        setUrl(target.url);
        setToken(target.token || '');
        setFormProbe(null);
        return;
      }
    }
    clearForm();
  }, [open, initialEditId]);

  const startEdit = (node: BackendNode) => {
    setEditingId(node.id);
    setName(node.name);
    setUrl(node.url);
    setToken(node.token || '');
    setFormProbe(null);
  };

  const handleTestForm = async () => {
    setTestingForm(true);
    setFormProbe({ state: 'checking' });
    try {
      const normalized = normalizeBackendUrl(url);
      const res = await probeBackend(normalized, token.trim() || undefined);
      setFormProbe(res);
      if (res.state === 'online' && !name.trim() && res.hostname) {
        setName(res.hostname);
      }
    } finally {
      setTestingForm(false);
    }
  };

  const handleSubmitForm = () => {
    if (!token.trim()) {
      toast.error({
        title: '请填写访问令牌',
        description: 'uulink 控制 API 强制要求 Bearer Token，请填写 config.json 中设置的或启动时随机生成的令牌。',
      });
      return;
    }
    const normalized = normalizeBackendUrl(url);
    const finalName = name.trim() || displayBackendHost(normalized);
    const node: BackendNode = {
      id: editingId || `node-${Date.now()}`,
      name: finalName,
      url: normalized,
      token: token.trim(),
    };
    onUpsertBackend(node, true);
    toast.success({
      title: editingId ? '已更新后端节点' : '已添加并切换到新节点',
      description: `${node.name} (${displayBackendHost(node.url)})`,
    });
    clearForm();
    onOpenChange(false);
  };

  const mixedWarning = isMixedContentRisk(url);
  const configSnippet = '{"api":{"enabled":true,"listen":"127.0.0.1:19800","token":"your-secret-token"}}';

  return (
    <UUDialog
      open={open}
      onOpenChange={onOpenChange}
      title="后端节点管理"
      description="连接并切换在 config.json 中开启了 api.enabled 的多台 uulink 节点。"
      widthClass="!w-[min(680px,calc(100vw-32px))]"
    >
      <div className="space-y-5">
        <div>
          <div className="flex items-center justify-between gap-3 mb-2.5">
            <span className="text-[13px] font-medium text-[var(--uu-text-secondary)]">
              已保存节点（{backends.length}）
            </span>
            <UUButton
              variant="ghost"
              size="sm"
              loading={probingAll}
              onClick={() => void probeAllNodes(backends)}
            >
              <RefreshCw className="w-3.5 h-3.5" />
              全部测活
            </UUButton>
          </div>

          <div className="backend-list">
            {backends.map((node) => {
              const isActive = node.id === activeId;
              const probe = probes[node.id];
              const dotClass =
                probe?.state === 'online'
                  ? 'is-live'
                  : probe?.state === 'unauthorized'
                    ? 'is-warning'
                    : probe?.state === 'offline'
                      ? 'state-error'
                      : 'state-starting';

              return (
                <div
                  key={node.id}
                  className={`backend-row ${isActive ? 'is-active' : ''}`}
                >
                  <div className="backend-row-main">
                    <div className="backend-row-title">
                      <span className={`state-dot ${dotClass}`} />
                      <span>{node.name}</span>
                      {isActive && (
                        <span className="uu-status-tag uu-status-tag--info">当前</span>
                      )}
                      {node.token && (
                        <span
                          className="inline-flex items-center text-[var(--uu-text-muted)]"
                          title="已配置 Bearer Token"
                        >
                          <Lock className="w-3.5 h-3.5" />
                        </span>
                      )}
                    </div>
                    <div className="backend-row-meta">
                      <span className="font-mono-code">{displayBackendHost(node.url)}</span>
                      {probe?.state === 'online' && (
                        <span className="text-[var(--uu-signal-text)] font-mono-code">
                          {probe.latencyMs} ms · {probe.hostname || '在线'}
                          {probe.version ? ` · ${probe.version}` : ''}
                          {typeof probe.activeTunnels === 'number'
                            ? ` · ${probe.activeTunnels} 隧道`
                            : ''}
                        </span>
                      )}
                      {probe?.state === 'unauthorized' && (
                        <span className="text-[var(--uu-warning-text)]">需要访问令牌 (401)</span>
                      )}
                      {probe?.state === 'offline' && (
                        <span className="text-[var(--uu-danger-text)]">无法连接</span>
                      )}
                      {probe?.state === 'checking' && <span>探测中…</span>}
                    </div>
                  </div>

                  <div className="backend-row-actions">
                    {!isActive && (
                      <UUButton
                        variant="primary"
                        size="sm"
                        onClick={() => {
                          onSelectBackend(node.id);
                          onOpenChange(false);
                        }}
                      >
                        <Check className="w-3.5 h-3.5" />
                        切换
                      </UUButton>
                    )}
                    <button
                      type="button"
                      className="row-action"
                      title="复制快捷接入链接（不含令牌）"
                      aria-label={`复制 ${node.name} 的接入链接`}
                      onClick={() => {
                        const link = buildShareConsoleLink(node);
                        void copyToClipboard(link).then((ok) => {
                          if (ok) {
                            toast.success({
                              title: '已复制节点接入链接',
                              description: '不含 Token，打开后可一键导入该后端。',
                            });
                          }
                        });
                      }}
                    >
                      <Link2 />
                    </button>
                    <button
                      type="button"
                      className="row-action"
                      title="编辑节点"
                      aria-label={`编辑 ${node.name}`}
                      onClick={() => startEdit(node)}
                    >
                      <Pencil />
                    </button>
                    <button
                      type="button"
                      className="row-action row-action--danger"
                      title={backends.length <= 1 ? '至少保留一个节点' : '删除节点'}
                      aria-label={`删除 ${node.name}`}
                      disabled={backends.length <= 1}
                      onClick={() => {
                        onDeleteBackend(node.id);
                        if (editingId === node.id) clearForm();
                      }}
                    >
                      <Trash2 />
                    </button>
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        <div className="border-t border-[var(--uu-border)] pt-4">
          <div className="flex items-center justify-between gap-2 mb-3">
            <div className="inline-flex items-center gap-2 text-[14px] font-semibold text-[var(--uu-text)]">
              <Server className="w-4 h-4 text-[var(--uu-accent-text)]" />
              {editingId ? '编辑后端节点' : '添加新后端节点'}
            </div>
            {editingId && (
              <button type="button" className="text-action" onClick={clearForm}>
                取消编辑
              </button>
            )}
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="field">
              <label className="field-label">节点名称</label>
              <UUInput
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例如：家里 PC / 实验室 NAS"
                aria-label="节点名称"
              />
            </div>
            <div className="field">
              <label className="field-label">后端 API 地址</label>
              <UUInput
                value={url}
                onChange={(e) => setUrl(e.target.value)}
                placeholder="http://192.168.1.8:19800"
                className="font-mono-code"
                aria-label="后端 API 地址"
              />
            </div>
          </div>

          <div className="field mt-3">
            <label className="field-label">
              访问令牌 <code>api.token 必填</code>
            </label>
            <UUInput
              type="password"
              value={token}
              onChange={(e) => setToken(e.target.value)}
              placeholder="填写 config.json 的 api.token 或进程启动时输出的随机令牌"
              className="font-mono-code"
              aria-label="访问令牌"
            />
          </div>

          {mixedWarning && (
            <div className="uu-callout mt-3">
              <AlertTriangle className="w-4 h-4" />
              <div>
                当前页面通过 HTTPS 访问，浏览器可能会拦截指向局域网 HTTP 后端的请求。建议给远端配置 HTTPS 反代，或通过 HTTP 打开控制台。
              </div>
            </div>
          )}

          {formProbe && formProbe.state !== 'checking' && (
            <div className="mt-3 text-[13px]">
              {formProbe.state === 'online' ? (
                <span className="uu-status-tag uu-status-tag--success">
                  连接成功 · {formProbe.latencyMs} ms · {formProbe.hostname} ({formProbe.version})
                </span>
              ) : formProbe.state === 'unauthorized' ? (
                <span className="uu-status-tag uu-status-tag--warning">
                  {formProbe.error}
                </span>
              ) : (
                <span className="uu-status-tag uu-status-tag--danger">
                  无法连接：{formProbe.error || '请检查地址、防火墙或 CORS'}
                </span>
              )}
            </div>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 mt-4">
            <UUButton
              variant="secondary"
              size="sm"
              loading={testingForm}
              onClick={() => void handleTestForm()}
            >
              <Wifi className="w-3.5 h-3.5" />
              测试连接
            </UUButton>
            <UUButton variant="primary" size="sm" onClick={handleSubmitForm}>
              <Plus className="w-3.5 h-3.5" />
              {editingId ? '保存并切换' : '添加并连接'}
            </UUButton>
          </div>
        </div>

        <div className="command-bar">
          <code title={configSnippet}>{configSnippet}</code>
          <UUButton
            variant="ghost"
            size="sm"
            onClick={() =>
              void copyToClipboard(configSnippet).then((ok) => {
                if (ok) toast.success({ title: '已复制 api 配置片段' });
              })
            }
          >
            <Copy className="w-3.5 h-3.5" />
            复制配置片段
          </UUButton>
        </div>
      </div>
    </UUDialog>
  );
}
