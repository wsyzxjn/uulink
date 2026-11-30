import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  ChevronRight,
  Copy,
  LogIn,
  LogOut,
  RefreshCw,
  RotateCcw,
  Save,
  Sliders,
  UserCheck,
} from 'lucide-react';
import type { AccountInfo, ConfigPayload, DashboardStatus } from '@/types/uulink';
import { copyToClipboard } from '@/lib/format';
import {
  UUButton,
  UUInput,
  UUSelect,
  toast,
} from '@/components/ui/Primitives';

interface SettingsViewProps {
  status: DashboardStatus | null;
  account: AccountInfo | null;
  config: ConfigPayload | null;
  onSaveConfig: (next: ConfigPayload) => Promise<void>;
  onOpenLogin: () => void;
  onLogout: () => Promise<void>;
  onRefreshAccount: () => Promise<void>;
  onDirtyChange?: (dirty: boolean) => void;
}

const DEFAULT_NETWORK_FORM = {
  sessionLimit: '16',
  apiTimeout: '60',
  transportTimeout: '30',
  keepaliveSec: '30',
  udpBufferMB: '4',
  maxInFlight: '128',
};

function extractSettingsState(config: ConfigPayload | null, statusLevel?: string) {
  const configLevel = (config?.log_level || statusLevel || 'info').toLowerCase();
  const logLevel: 'debug' | 'info' | 'warn' | 'error' =
    configLevel === 'debug' ||
    configLevel === 'info' ||
    configLevel === 'warn' ||
    configLevel === 'error'
      ? configLevel
      : 'info';
  return {
    hostname: config?.hostname || '',
    platform: String(config?.platform || 0),
    sessionMode: (config?.session_mode === 'manual' ? 'manual' : 'auto') as 'auto' | 'manual',
    sessions: String(config?.sessions || 4),
    logLevel,
    sessionLimit: String(config?.network?.session_limit || 16),
    apiTimeout: String(config?.network?.api_timeout_seconds || 60),
    transportTimeout: String(config?.network?.transport_timeout_seconds || 30),
    keepaliveSec: String(config?.network?.keepalive_seconds || 30),
    udpBufferMB: String(
      Math.max(
        1,
        Math.round((config?.network?.udp_buffer_bytes || 4194304) / (1024 * 1024)),
      ),
    ),
    maxInFlight: String(config?.network?.max_in_flight || 128),
  };
}

export function SettingsView({
  status,
  account,
  config,
  onSaveConfig,
  onOpenLogin,
  onLogout,
  onRefreshAccount,
  onDirtyChange,
}: SettingsViewProps) {
  const baseline = useMemo(
    () => extractSettingsState(config, status?.log_level),
    [config, status?.log_level],
  );

  const [hostname, setHostname] = useState(baseline.hostname);
  const [platform, setPlatform] = useState(baseline.platform);
  const [sessionMode, setSessionMode] = useState<'auto' | 'manual'>(baseline.sessionMode);
  const [sessions, setSessions] = useState(baseline.sessions);
  const [logLevel, setLogLevel] = useState<'debug' | 'info' | 'warn' | 'error'>(baseline.logLevel);
  const [sessionLimit, setSessionLimit] = useState(baseline.sessionLimit);
  const [apiTimeout, setApiTimeout] = useState(baseline.apiTimeout);
  const [transportTimeout, setTransportTimeout] = useState(baseline.transportTimeout);
  const [keepaliveSec, setKeepaliveSec] = useState(baseline.keepaliveSec);
  const [udpBufferMB, setUdpBufferMB] = useState(baseline.udpBufferMB);
  const [maxInFlight, setMaxInFlight] = useState(baseline.maxInFlight);
  const [saving, setSaving] = useState(false);

  const resetForm = useCallback(() => {
    setHostname(baseline.hostname);
    setPlatform(baseline.platform);
    setSessionMode(baseline.sessionMode);
    setSessions(baseline.sessions);
    setLogLevel(baseline.logLevel);
    setSessionLimit(baseline.sessionLimit);
    setApiTimeout(baseline.apiTimeout);
    setTransportTimeout(baseline.transportTimeout);
    setKeepaliveSec(baseline.keepaliveSec);
    setUdpBufferMB(baseline.udpBufferMB);
    setMaxInFlight(baseline.maxInFlight);
  }, [baseline]);

  useEffect(() => {
    resetForm();
  }, [resetForm]);

  const dirty = Boolean(
    config &&
      (hostname !== baseline.hostname ||
        platform !== baseline.platform ||
        sessionMode !== baseline.sessionMode ||
        sessions !== baseline.sessions ||
        logLevel !== baseline.logLevel ||
        sessionLimit !== baseline.sessionLimit ||
        apiTimeout !== baseline.apiTimeout ||
        transportTimeout !== baseline.transportTimeout ||
        keepaliveSec !== baseline.keepaliveSec ||
        udpBufferMB !== baseline.udpBufferMB ||
        maxInFlight !== baseline.maxInFlight),
  );

  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const handleResetNetworkDefaults = () => {
    setSessionLimit(DEFAULT_NETWORK_FORM.sessionLimit);
    setApiTimeout(DEFAULT_NETWORK_FORM.apiTimeout);
    setTransportTimeout(DEFAULT_NETWORK_FORM.transportTimeout);
    setKeepaliveSec(DEFAULT_NETWORK_FORM.keepaliveSec);
    setUdpBufferMB(DEFAULT_NETWORK_FORM.udpBufferMB);
    setMaxInFlight(DEFAULT_NETWORK_FORM.maxInFlight);
    toast.info({ title: '已填充推荐网络默认值', description: '点击“保存设置”写入 config.json。' });
  };

  const handleSave = async () => {
    if (!config) return;
    setSaving(true);
    try {
      const udpBytes = Math.max(1, Number(udpBufferMB) || 4) * 1024 * 1024;
      await onSaveConfig({
        ...config,
        hostname: hostname.trim(),
        platform: Number(platform) || 0,
        session_mode: sessionMode,
        sessions: Math.max(1, Number(sessions) || 4),
        log_level: logLevel,
        network: {
          ...config.network,
          session_limit: Math.min(64, Math.max(1, Number(sessionLimit) || 16)),
          api_timeout_seconds: Math.max(5, Number(apiTimeout) || 60),
          transport_timeout_seconds: Math.max(5, Number(transportTimeout) || 30),
          keepalive_seconds: Math.max(5, Number(keepaliveSec) || 30),
          udp_buffer_bytes: udpBytes,
          max_in_flight: Math.max(16, Number(maxInFlight) || 128),
        },
      });
    } finally {
      setSaving(false);
    }
  };

  const accountPillTone = account?.valid
    ? 'uu-status-tag--success'
    : account?.logged_in
      ? 'uu-status-tag--warning'
      : '';

  const accountState = account?.valid
    ? '凭证有效'
    : account?.logged_in
      ? '凭证已过期'
      : '访客状态';

  return (
    <div>
      <header className="page-head">
        <div className="page-head-copy">
          <h1 className="page-title">系统设置</h1>
          <p className="page-sub">
            账号授权、本机身份与网络运行参数。配置更改保存后原子写入 config.json。
          </p>
        </div>
        <div className="page-actions">
          <UUButton
            variant={dirty ? 'primary' : 'secondary'}
            loading={saving}
            disabled={!config || !dirty}
            onClick={() => void handleSave()}
          >
            <Save className="w-4 h-4" />
            {dirty ? '保存设置' : '已同步'}
          </UUButton>
        </div>
      </header>

      <div className="stack-panels">
        <section className="uu-panel uu-panel-padded" aria-labelledby="account-title">
          <div className="account-row">
            <div className="account-main">
              <div className="account-avatar-lg">
                {account?.nickname ? account.nickname.slice(0, 1).toUpperCase() : 'UU'}
              </div>
              <div className="min-w-0">
                <div className="account-name">
                  <h2 id="account-title">
                    {account?.valid ? account.nickname || '已登录 UU 远程账号' : '未登录账号'}
                  </h2>
                  <span className={`uu-status-tag ${accountPillTone}`}>
                    <span
                      className={`state-dot ${
                        account?.valid
                          ? 'is-live'
                          : account?.logged_in
                            ? 'is-warning'
                            : 'state-stopped'
                      }`}
                    />
                    {accountState}
                  </span>
                </div>
                <div className="account-ids">
                  User ID {account?.user_id || '-'} · Client ID {config?.client_id || '-'}
                </div>
                {account?.error && <div className="account-error">{account.error}</div>}
              </div>
            </div>

            <div className="account-actions">
              <UUButton variant="ghost" size="sm" onClick={() => void onRefreshAccount()}>
                <RefreshCw className="w-3.5 h-3.5" />
                校验状态
              </UUButton>
              {account?.logged_in ? (
                <>
                  <UUButton
                    variant={account.valid ? 'secondary' : 'primary'}
                    size="sm"
                    onClick={onOpenLogin}
                  >
                    <UserCheck className="w-3.5 h-3.5" />
                    重新授权
                  </UUButton>
                  <UUButton variant="danger" size="sm" onClick={() => void onLogout()}>
                    <LogOut className="w-3.5 h-3.5" />
                    退出登录
                  </UUButton>
                </>
              ) : (
                <UUButton variant="primary" size="sm" onClick={onOpenLogin}>
                  <LogIn className="w-3.5 h-3.5" />
                  立即登录
                </UUButton>
              )}
            </div>
          </div>
        </section>

        <section className="uu-panel overflow-hidden" aria-labelledby="identity-title">
          <div className="panel-head">
            <div>
              <h2 id="identity-title">本机身份与会话策略</h2>
              <p>主机显示名、协议平台身份、默认并发会话池与日志级别</p>
            </div>
          </div>
          <div className="uu-panel-padded pt-1">
            <div className="form-grid">
              <div className="field">
                <label className="field-label">
                  设备显示名称 <code>hostname</code>
                </label>
                <UUInput
                  value={hostname}
                  onChange={(event) => setHostname(event.target.value)}
                  placeholder="留空则使用系统主机名"
                  aria-label="设备显示名称"
                />
              </div>

              <div className="field">
                <label className="field-label">
                  协议平台身份 <code>platform</code>
                </label>
                <UUSelect
                  value={platform}
                  onValueChange={setPlatform}
                  ariaLabel="协议平台身份"
                  options={[
                    { value: '0', label: '自动跟随当前系统' },
                    { value: '4', label: 'macOS' },
                    { value: '1', label: 'Windows' },
                  ]}
                />
              </div>

              <div className="field">
                <label className="field-label">
                  中继池策略 <code>session_mode</code>
                </label>
                <UUSelect
                  value={sessionMode}
                  onValueChange={setSessionMode}
                  ariaLabel="中继池策略"
                  options={[
                    { value: 'auto', label: '自动，检测到中继后扩容' },
                    { value: 'manual', label: '手动，固定会话数量' },
                  ]}
                />
              </div>

              <div className="field">
                <label className="field-label">
                  默认目标会话数 <code>sessions</code>
                </label>
                <UUInput
                  type="number"
                  min={1}
                  max={64}
                  value={sessions}
                  onChange={(event) => setSessions(event.target.value)}
                  className="font-mono-code"
                  aria-label="默认目标会话数"
                />
              </div>

              <div className="field">
                <label className="field-label">
                  运行时日志级别 <code>log_level</code>
                </label>
                <UUSelect
                  value={logLevel}
                  onValueChange={setLogLevel}
                  ariaLabel="日志级别"
                  options={[
                    { value: 'debug', label: 'DEBUG，详细协议日志' },
                    { value: 'info', label: 'INFO，标准运行日志' },
                    { value: 'warn', label: 'WARN，仅告警与错误' },
                    { value: 'error', label: 'ERROR，仅错误' },
                  ]}
                />
              </div>

              <div className="field">
                <label className="field-label">
                  本机设备 ID <code>device_id</code>
                </label>
                <div className="input-with-action">
                  <UUInput
                    value={config?.device_id || status?.device_id || '未注册'}
                    readOnly
                    className="font-mono-code text-[var(--uu-text-secondary)]"
                    aria-label="本机设备 ID"
                  />
                  <UUButton
                    variant="secondary"
                    onClick={() => {
                      const id = config?.device_id || status?.device_id;
                      if (!id) return;
                      void copyToClipboard(id).then((ok) => {
                        if (ok) toast.success({ title: '已复制设备 ID', description: id });
                      });
                    }}
                    disabled={!(config?.device_id || status?.device_id)}
                  >
                    <Copy className="w-4 h-4" />
                    复制
                  </UUButton>
                </div>
              </div>
            </div>

            <details className="uu-disclosure mt-5">
              <summary>
                <ChevronRight className="uu-disclosure-chevron" />
                <Sliders className="w-3.5 h-3.5 text-[var(--uu-text-muted)]" />
                <span>高级网络与传输调优</span>
                <span className="uu-disclosure-meta">超时、心跳、UDP 缓冲与并发窗口</span>
              </summary>
              <div className="uu-disclosure-body">
                <div className="form-grid form-grid-3">
                  <div className="field">
                    <label className="field-label">
                      会话池上限 <code>session_limit</code>
                    </label>
                    <UUInput
                      type="number"
                      min={1}
                      max={64}
                      value={sessionLimit}
                      onChange={(event) => setSessionLimit(event.target.value)}
                      className="font-mono-code"
                      aria-label="会话池上限"
                    />
                  </div>

                  <div className="field">
                    <label className="field-label">
                      API 超时 (秒) <code>api_timeout_seconds</code>
                    </label>
                    <UUInput
                      type="number"
                      value={apiTimeout}
                      onChange={(event) => setApiTimeout(event.target.value)}
                      className="font-mono-code"
                      aria-label="API 超时秒数"
                    />
                  </div>

                  <div className="field">
                    <label className="field-label">
                      传输握手超时 (秒) <code>transport_timeout_seconds</code>
                    </label>
                    <UUInput
                      type="number"
                      value={transportTimeout}
                      onChange={(event) => setTransportTimeout(event.target.value)}
                      className="font-mono-code"
                      aria-label="传输握手超时秒数"
                    />
                  </div>

                  <div className="field">
                    <label className="field-label">
                      心跳保活 (秒) <code>keepalive_seconds</code>
                    </label>
                    <UUInput
                      type="number"
                      value={keepaliveSec}
                      onChange={(event) => setKeepaliveSec(event.target.value)}
                      className="font-mono-code"
                      aria-label="心跳保活秒数"
                    />
                  </div>

                  <div className="field">
                    <label className="field-label">
                      UDP 缓冲区 (MB) <code>udp_buffer_bytes</code>
                    </label>
                    <UUInput
                      type="number"
                      min={1}
                      max={64}
                      value={udpBufferMB}
                      onChange={(event) => setUdpBufferMB(event.target.value)}
                      className="font-mono-code"
                      aria-label="UDP 缓冲区 MB"
                    />
                  </div>

                  <div className="field">
                    <label className="field-label">
                      最大在途包 <code>max_in_flight</code>
                    </label>
                    <UUInput
                      type="number"
                      value={maxInFlight}
                      onChange={(event) => setMaxInFlight(event.target.value)}
                      className="font-mono-code"
                      aria-label="最大并发在途包"
                    />
                  </div>
                </div>

                <div className="mt-4 flex justify-end">
                  <UUButton variant="ghost" size="sm" onClick={handleResetNetworkDefaults}>
                    <RotateCcw className="w-3.5 h-3.5" />
                    恢复推荐默认值
                  </UUButton>
                </div>
              </div>
            </details>
          </div>

          <div className="settings-meta">
            <span>{status?.version_full || 'uulink dashboard'}</span>
            <span>配置文件 {status?.config_path || 'config.json'}</span>
          </div>
        </section>
      </div>

      {dirty && (
        <div className="dirty-bar" role="status">
          <div className="dirty-bar-copy">
            <span className="state-dot is-warning" />
            <span>系统设置有未保存的更改</span>
          </div>
          <div className="dirty-bar-actions">
            <UUButton variant="ghost" size="sm" onClick={resetForm}>
              <RotateCcw className="w-3.5 h-3.5" />
              放弃
            </UUButton>
            <UUButton variant="primary" size="sm" loading={saving} onClick={() => void handleSave()}>
              <Save className="w-3.5 h-3.5" />
              保存设置
            </UUButton>
          </div>
        </div>
      )}
    </div>
  );
}
