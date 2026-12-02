import { useEffect, useState } from "react";
import QRCode from "qrcode";
import { CheckCircle2, ExternalLink, Loader2, QrCode, RefreshCw, Smartphone } from "lucide-react";
import type { ApiClient } from "@/lib/api";
import type { QRLoginStatus } from "@/types/uulink";
import {
  UUButton,
  UUDialog,
  UUInput,
  UUTabs,
  UUTabsPanel,
  toast,
} from "@/components/ui/Primitives";

interface LoginDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  demoMode: boolean;
  client: ApiClient;
  onSuccess: () => void;
}

export function LoginDialog({ open, onOpenChange, demoMode, client, onSuccess }: LoginDialogProps) {
  const [method, setMethod] = useState<"qr" | "sms">("qr");
  const [qrState, setQrState] = useState<QRLoginStatus>({ active: false, status: "idle" });
  const [qrDataUrl, setQrDataUrl] = useState<string>("");
  const [qrLoading, setQrLoading] = useState(false);

  const [countryCode, setCountryCode] = useState("+86");
  const [mobile, setMobile] = useState("");
  const [smsCode, setSmsCode] = useState("");
  const [countdown, setCountdown] = useState(0);
  const [smsSending, setSmsSending] = useState(false);
  const [smsSubmitting, setSmsSubmitting] = useState(false);

  const startQR = async () => {
    setQrLoading(true);
    setQrDataUrl("");
    try {
      if (demoMode) {
        const fakeUrl = "https://uuyc.163.com/login/demo?token=uulink-preview";
        const svgUrl = await QRCode.toDataURL(fakeUrl, {
          width: 220,
          margin: 2,
          color: { dark: "#0B1324", light: "#FFFFFF" },
        });
        setQrDataUrl(svgUrl);
        setQrState({ active: true, status: "pending", qrcode_url: fakeUrl });
        return;
      }
      const res = await client.startQRLogin();
      setQrState(res);
      if (res.qrcode_url) {
        const url = await QRCode.toDataURL(res.qrcode_url, {
          width: 220,
          margin: 2,
          color: { dark: "#0B1324", light: "#FFFFFF" },
        });
        setQrDataUrl(url);
      }
    } catch (err) {
      toast.error({
        title: "获取登录二维码失败",
        description: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setQrLoading(false);
    }
  };

  useEffect(() => {
    if (!open) {
      if (!demoMode && qrState.active) {
        void client.cancelQRLogin().catch(() => {});
      }
      setQrState({ active: false, status: "idle" });
      setQrDataUrl("");
      return;
    }
    if (method === "qr") {
      void startQR();
    }
  }, [open, method]);

  useEffect(() => {
    if (!open || demoMode || method !== "qr" || !qrState.active) return;
    const timer = window.setInterval(async () => {
      try {
        const status = await client.getQRStatus();
        setQrState(status);
        if (status.status === "confirmed") {
          toast.success({
            title: "扫码登录成功",
            description: status.nickname
              ? `欢迎回来，${status.nickname}`
              : "账号凭证已写入 config.json",
          });
          onSuccess();
          onOpenChange(false);
        }
      } catch {
        // Ignore transient poll errors
      }
    }, 1800);
    return () => window.clearInterval(timer);
  }, [open, demoMode, method, qrState.active, client, onSuccess, onOpenChange]);

  useEffect(() => {
    if (countdown <= 0) return;
    const id = window.setTimeout(() => setCountdown((c) => c - 1), 1000);
    return () => window.clearTimeout(id);
  }, [countdown]);

  const handleSendSMS = async () => {
    if (!mobile.trim()) {
      toast.error({ title: "请输入手机号码" });
      return;
    }
    setSmsSending(true);
    try {
      if (demoMode) {
        setCountdown(60);
        toast.success({
          title: "演示模式：验证码已发送",
          description: "可输入任意 6 位数字体验登录流程",
        });
        return;
      }
      await client.sendSMSCode(countryCode, mobile.trim());
      setCountdown(60);
      toast.success({ title: "验证码已发送", description: `已发送至 ${countryCode} ${mobile}` });
    } catch (err) {
      toast.error({
        title: "发送验证码失败",
        description: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setSmsSending(false);
    }
  };

  const handleSMSLogin = async () => {
    if (!mobile.trim() || !smsCode.trim()) {
      toast.error({ title: "请填写手机号与验证码" });
      return;
    }
    setSmsSubmitting(true);
    try {
      if (demoMode) {
        toast.success({
          title: "演示模式登录成功",
          description: "启动 uulink dashboard 可使用真实账号",
        });
        onSuccess();
        onOpenChange(false);
        return;
      }
      const res = await client.loginSMS(countryCode, mobile.trim(), smsCode.trim());
      toast.success({
        title: "短信登录成功",
        description: res.nickname ? `已登录账号：${res.nickname}` : "凭证已写入 config.json",
      });
      onSuccess();
      onOpenChange(false);
    } catch (err) {
      toast.error({
        title: "登录失败",
        description: err instanceof Error ? err.message : String(err),
      });
    } finally {
      setSmsSubmitting(false);
    }
  };

  return (
    <UUDialog
      open={open}
      onOpenChange={onOpenChange}
      title="登录 UU 远程"
      description="登录后同步同账号设备，并作为控制端加入远程协助。"
    >
      <UUTabs
        value={method}
        onValueChange={setMethod}
        tabs={[
          { value: "qr", label: "UU 远程扫码登录", icon: <QrCode className="w-3.5 h-3.5" /> },
          { value: "sms", label: "手机验证码登录", icon: <Smartphone className="w-3.5 h-3.5" /> },
        ]}
      >
        <UUTabsPanel value="qr">
          <div className="flex flex-col items-center py-3">
            <div className="relative flex h-[228px] w-[228px] items-center justify-center rounded-[12px] border border-[var(--uu-border-strong)] bg-white p-3 shadow-sm">
              {qrLoading ? (
                <div className="flex flex-col items-center gap-2 text-[#475569]">
                  <Loader2 className="w-7 h-7 animate-spin text-[var(--uu-accent)]" />
                  <span className="text-[13px] font-medium">正在生成登录二维码</span>
                </div>
              ) : qrDataUrl ? (
                <img
                  src={qrDataUrl}
                  alt="UU Remote Login QR Code"
                  className={`w-full h-full rounded-[6px] ${
                    qrState.status === "expired" || qrState.status === "error"
                      ? "opacity-25 blur-[2px]"
                      : ""
                  }`}
                />
              ) : (
                <span className="text-[13px] text-[#64748b]">二维码未就绪</span>
              )}

              {(qrState.status === "expired" || qrState.status === "error") && (
                <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 rounded-[12px] bg-[#0b111c]/80 p-4 text-center">
                  <span className="text-[13px] text-white font-medium">
                    {qrState.error || "二维码已失效"}
                  </span>
                  <UUButton variant="primary" size="sm" onClick={startQR}>
                    <RefreshCw className="w-3.5 h-3.5" />
                    刷新二维码
                  </UUButton>
                </div>
              )}

              {qrState.status === "scanned" && (
                <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 rounded-[12px] bg-[#0b111c]/85 p-4 text-center">
                  <CheckCircle2 className="w-9 h-9 text-[#34d399]" />
                  <span className="text-[14px] font-semibold text-white">已扫描</span>
                  <span className="text-[13px] text-[#cbd5e1]">
                    请在手机 UU 远程 App 上确认登录
                  </span>
                </div>
              )}
            </div>

            <div className="mt-4 flex flex-col items-center gap-2 text-center">
              <p className="m-0 inline-flex items-center gap-2 text-[13px] text-[var(--uu-text-secondary)]">
                <span
                  className={`state-dot ${
                    qrState.status === "scanned"
                      ? "is-live"
                      : qrState.status === "expired" || qrState.status === "error"
                        ? "state-error"
                        : "is-warning"
                  }`}
                />
                {qrState.status === "scanned"
                  ? "等待手机端确认授权"
                  : qrState.status === "expired"
                    ? "二维码已过期"
                    : qrState.status === "error"
                      ? "登录发生错误"
                      : "打开手机 UU 远程 App 扫一扫"}
              </p>

              <div className="flex items-center gap-2 mt-1">
                <UUButton variant="ghost" size="sm" onClick={startQR} loading={qrLoading}>
                  <RefreshCw className="w-3.5 h-3.5" />
                  重新生成
                </UUButton>
                {qrState.qrcode_url && (
                  <a
                    href={qrState.qrcode_url}
                    target="_blank"
                    rel="noreferrer"
                    className="inline-flex items-center gap-1 px-2 py-1 text-[13px] text-[var(--uu-accent-text)] hover:underline"
                  >
                    <ExternalLink className="w-3.5 h-3.5" />
                    打开授权链接
                  </a>
                )}
              </div>
            </div>
          </div>
        </UUTabsPanel>

        <UUTabsPanel value="sms">
          <div className="space-y-4 py-2">
            <div className="field">
              <label className="field-label">手机号码</label>
              <div className="flex gap-2">
                <UUInput
                  value={countryCode}
                  onChange={(e) => setCountryCode(e.target.value)}
                  className="!w-20 text-center font-mono-code"
                  placeholder="+86"
                  aria-label="国家或地区区号"
                />
                <UUInput
                  value={mobile}
                  onChange={(e) => setMobile(e.target.value)}
                  placeholder="请输入 11 位手机号"
                  className="font-mono-code"
                  aria-label="手机号码"
                  autoComplete="tel-national"
                />
              </div>
            </div>

            <div className="field">
              <label className="field-label">短信验证码</label>
              <div className="flex gap-2">
                <UUInput
                  value={smsCode}
                  onChange={(e) => setSmsCode(e.target.value)}
                  placeholder="6 位数字验证码"
                  className="font-mono-code tracking-widest"
                  aria-label="短信验证码"
                  autoComplete="one-time-code"
                  inputMode="numeric"
                />
                <UUButton
                  variant="outline"
                  disabled={countdown > 0}
                  loading={smsSending}
                  onClick={handleSendSMS}
                  className="shrink-0 min-w-[110px]"
                >
                  {countdown > 0 ? `${countdown}s 后重发` : "获取验证码"}
                </UUButton>
              </div>
            </div>

            <div className="pt-2 flex justify-end gap-2">
              <UUButton variant="ghost" onClick={() => onOpenChange(false)}>
                取消
              </UUButton>
              <UUButton variant="primary" loading={smsSubmitting} onClick={handleSMSLogin}>
                验证并登录
              </UUButton>
            </div>
          </div>
        </UUTabsPanel>
      </UUTabs>
    </UUDialog>
  );
}
