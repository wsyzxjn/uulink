import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vite-plus/test";
import { DEMO_TUNNELS } from "@/lib/api";
import { OverviewView } from "./OverviewView";

it("shows the RTT of the negotiated TCP transport on each session", () => {
  const sctp = {
    smoothed_rtt_ms: 3,
    congestion_window_bytes: 16384,
    receiver_window_bytes: 16384,
    buffered_amount_bytes: 0,
  };
  const quic = { smoothed_rtt_ms: 47, packets_lost: 2, bytes_sent: 1000, bytes_received: 1000 };
  const common = { id: "primary", active_streams: 1, sctp, queue_delay_ms: 12, busy: true };
  const render = (tcp_protocol: "quic" | "sctp" | undefined, measured: boolean) =>
    renderToStaticMarkup(
      <OverviewView
        status={null}
        account={null}
        devices={[]}
        logs={[]}
        activeBackend={{ id: "local", name: "local", url: "" }}
        tunnels={[
          {
            ...DEMO_TUNNELS[0],
            status: "running",
            bond_paths: 3,
            bonded_streams: 1,
            udp_migrations: 2,
            bulk_send_limit_bytes_per_second: 1048576,
            session_stats: [{ ...common, tcp_protocol, quic: measured ? quic : undefined }],
          },
        ]}
        onNavigate={vi.fn()}
        onOpenLogin={vi.fn()}
        onOpenConnect={vi.fn()}
        onOpenBackends={vi.fn()}
        onStartTunnel={vi.fn()}
        onStopTunnel={vi.fn()}
        onRestartTunnel={vi.fn()}
        onInspectLogs={vi.fn()}
      />,
    );

  const quicRow = render("quic", true);
  expect(quicRow).toContain("<td>QUIC</td><td>47 ms</td>");
  expect(quicRow).toContain("聚合 3 条路径 · 1 条流");
  expect(quicRow).toContain("UDP 迁移 2 次");
  expect(quicRow).toContain("大流量发送上限 1.00 MB/s");
  expect(quicRow).toContain("<td>12 ms</td>");
  expect(quicRow).toContain("1 · 繁忙");
  expect(quicRow).not.toContain("<td>16.0 KB</td>");
  expect(render("quic", false)).toContain("<td>QUIC</td><td>—</td>");
  expect(render("sctp", false)).toContain("<td>SCTP</td><td>3.0 ms</td>");
  expect(render(undefined, false)).not.toContain("<td>3.0 ms</td>");
});
