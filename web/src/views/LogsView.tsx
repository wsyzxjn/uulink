import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { Copy, Download, Pause, Play, Search, Trash2, X } from 'lucide-react';
import type { LogEntry } from '@/types/uulink';
import { copyToClipboard, formatTimeClock } from '@/lib/format';
import {
  UUButton,
  UUInput,
  UUSegmented,
  toast,
} from '@/components/ui/Primitives';

interface LogsViewProps {
  logs: LogEntry[];
  connected: boolean;
  initialKeyword?: string;
  onConsumeInitialKeyword?: () => void;
  onClearLogs: () => void;
}

function renderHighlightedMessage(message: string, keyword: string) {
  const query = keyword.trim();
  if (!query) return message;
  const lowerMsg = message.toLowerCase();
  const lowerQuery = query.toLowerCase();
  const parts: React.ReactNode[] = [];
  let cursor = 0;
  let idx = lowerMsg.indexOf(lowerQuery, cursor);
  let key = 0;
  while (idx !== -1) {
    if (idx > cursor) {
      parts.push(<Fragment key={key++}>{message.slice(cursor, idx)}</Fragment>);
    }
    parts.push(
      <mark key={key++} className="log-highlight">
        {message.slice(idx, idx + query.length)}
      </mark>,
    );
    cursor = idx + query.length;
    idx = lowerMsg.indexOf(lowerQuery, cursor);
  }
  if (cursor < message.length) {
    parts.push(<Fragment key={key++}>{message.slice(cursor)}</Fragment>);
  }
  return parts;
}

export function LogsView({
  logs,
  connected,
  initialKeyword,
  onConsumeInitialKeyword,
  onClearLogs,
}: LogsViewProps) {
  const [level, setLevel] = useState<'ALL' | 'DEBUG' | 'INFO' | 'WARN' | 'ERROR'>('ALL');
  const [keyword, setKeyword] = useState('');
  const [autoScroll, setAutoScroll] = useState(true);
  const bodyRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (initialKeyword) {
      setKeyword(initialKeyword);
      onConsumeInitialKeyword?.();
    }
  }, [initialKeyword, onConsumeInitialKeyword]);

  const levelCounts = useMemo(() => {
    const counts = { DEBUG: 0, INFO: 0, WARN: 0, ERROR: 0 };
    for (const entry of logs) {
      if (entry.level in counts) {
        counts[entry.level as keyof typeof counts]++;
      }
    }
    return counts;
  }, [logs]);

  const filtered = useMemo(() => {
    const query = keyword.trim().toLowerCase();
    return logs.filter((entry) => {
      if (level !== 'ALL' && entry.level !== level) return false;
      if (!query) return true;
      return (
        entry.message.toLowerCase().includes(query) ||
        entry.level.toLowerCase().includes(query)
      );
    });
  }, [logs, level, keyword]);

  useEffect(() => {
    if (autoScroll && bodyRef.current) {
      bodyRef.current.scrollTop = bodyRef.current.scrollHeight;
    }
  }, [filtered.length, autoScroll]);

  const serializeLogs = () =>
    filtered
      .map((entry) => `${entry.timestamp} [${entry.level}] ${entry.message}`)
      .join('\n');

  const handleCopyAll = async () => {
    if (await copyToClipboard(serializeLogs())) {
      toast.success({ title: `已复制 ${filtered.length} 条日志` });
    }
  };

  const handleDownload = () => {
    const blob = new Blob([serializeLogs()], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = `uulink-logs-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')}.log`;
    anchor.click();
    URL.revokeObjectURL(url);
    toast.success({ title: `已导出 ${filtered.length} 条日志` });
  };

  return (
    <div className="log-page">
      <header className="page-head">
        <div className="page-head-copy">
          <h1 className="page-title">实时日志</h1>
          <p className="page-sub">
            ICE 候选、信令、端口转发与安全策略的实时事件终端。
          </p>
        </div>
        <span className={`uu-status-tag ${connected ? 'uu-status-tag--success' : 'uu-status-tag--warning'}`}>
          <span className={`state-dot ${connected ? 'is-live' : 'is-warning'}`} />
          {connected ? 'SSE 实时流已连接' : '演示日志'}
        </span>
      </header>

      <div className="log-toolbar">
        <div className="toolbar-group">
          <UUSegmented
            value={level}
            onValueChange={setLevel}
            options={[
              { value: 'ALL', label: `全部 ${logs.length}` },
              { value: 'INFO', label: `INFO ${levelCounts.INFO}` },
              { value: 'WARN', label: `WARN ${levelCounts.WARN}` },
              { value: 'ERROR', label: `ERROR ${levelCounts.ERROR}` },
              { value: 'DEBUG', label: `DEBUG ${levelCounts.DEBUG}` },
            ]}
          />
          <div className="search-field">
            <Search />
            <UUInput
              value={keyword}
              onChange={(event) => setKeyword(event.target.value)}
              placeholder="过滤 ICE、relay、设备 ID"
              aria-label="过滤日志"
            />
          </div>
          {keyword && (
            <UUButton variant="ghost" size="sm" onClick={() => setKeyword('')}>
              <X className="w-3.5 h-3.5" />
              清除过滤
            </UUButton>
          )}
        </div>

        <div className="toolbar-group">
          <UUButton
            variant={autoScroll ? 'outline' : 'secondary'}
            size="sm"
            onClick={() => setAutoScroll((value) => !value)}
          >
            {autoScroll ? <Pause className="w-3.5 h-3.5" /> : <Play className="w-3.5 h-3.5" />}
            {autoScroll ? '暂停滚动' : '自动滚动'}
          </UUButton>
          <UUButton variant="secondary" size="sm" onClick={() => void handleCopyAll()}>
            <Copy className="w-3.5 h-3.5" />
            复制
          </UUButton>
          <UUButton variant="secondary" size="sm" onClick={handleDownload}>
            <Download className="w-3.5 h-3.5" />
            导出
          </UUButton>
          <UUButton variant="ghost" size="sm" onClick={onClearLogs}>
            <Trash2 className="w-3.5 h-3.5" />
            清屏
          </UUButton>
        </div>
      </div>

      <div className="log-console">
        <div className="log-console-bar">
          <span>uulink runtime stream</span>
          <span>
            {filtered.length} / {logs.length} 行
          </span>
        </div>

        <div className="log-console-body" ref={bodyRef}>
          {filtered.length === 0 ? (
            <div className="log-empty">暂无符合条件的日志记录</div>
          ) : (
            filtered.map((entry) => (
              <div className="log-line" key={entry.id}>
                <span className="log-time">{formatTimeClock(entry.timestamp)}</span>
                <span className="log-level" data-level={entry.level}>
                  {entry.level}
                </span>
                <span className="log-message">
                  {renderHighlightedMessage(entry.message, keyword)}
                </span>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
