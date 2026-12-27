"""Build the CLI or MyGo desktop app, or run tests, with QUIC and BBR."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def download_module(module, cwd, env):
    return json.loads(subprocess.check_output(
        ["go", "mod", "download", "-json", module], cwd=cwd, env=env,
    ))


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("build", "test", "desktop"):
        sys.exit("usage: python3 build/quic/go.py {build|test|desktop} [build or test arguments]")
    here = Path(__file__).resolve().parent
    root = here.parents[1]
    pion_module = "github.com/pion/webrtc/v4"
    sctp_module = "github.com/pion/sctp"
    environment = dict(os.environ, GOWORK="off")
    with tempfile.TemporaryDirectory(prefix="uulink-quic-build-") as directory:
        temp = Path(directory)

        # Patch pion/webrtc to expose a buffer-sized QUIC mux endpoint.
        pion_dep = download_module(pion_module, root, environment)
        pion = temp / "webrtc"
        shutil.copytree(pion_dep["Dir"], pion)
        for p in [pion, pion / "internal" / "mux"]:
            p.chmod(0o700)
        shutil.copyfile(here / "pion_endpoint.go.in", pion / "uulink_quic_endpoint.go")
        shutil.copyfile(here / "pion_mux_buffer.go.in", pion / "internal" / "mux" / "uulink_buffer.go")

        # Patch pion/sctp to use BBRv2-style congestion control + pacing.
        sctp_dep = download_module(sctp_module, root, environment)
        sctp_dir = temp / "sctp"
        shutil.copytree(sctp_dep["Dir"], sctp_dir)
        sctp_dir.chmod(0o700)
        shutil.copyfile(here / "sctp_bbr.go.in", sctp_dir / "uulink_bbr.go")
        if sys.argv[1] == "test":
            shutil.copyfile(here / "sctp_bbr_test.go.in", sctp_dir / "uulink_bbr_test.go")
        assoc_path = sctp_dir / "association.go"
        assoc_path.chmod(0o600)
        assoc = assoc_path.read_text(encoding="utf-8")
        sctp_patches = [
            # RFC 9260 section 7.2.4 counts only newly acknowledged TSNs.
            # Keep the HTNA update inside the existing !chunkPayload.acked block.
            (
                "\t\t\t}\n\n\t\t\tif sna32LT(htna, tsn) {\n\t\t\t\thtna = tsn\n\t\t\t}\n",
                "\t\t\t\tif sna32LT(htna, tsn) {\n\t\t\t\t\thtna = tsn\n\t\t\t\t}\n\t\t\t}\n",
                1,
            ),
            # An armed T3 is normal while DATA is in flight. Suppress the
            # RACK reordering window only during actual loss recovery.
            ("a.t3RTX.isRunning()", "a.t3RTX.inBackoff()", 1),
            (
                "\tcwndCAStep                uint32 // Step of congestion window increase at Congestion Avoidance\n",
                "\tcwndCAStep                uint32 // Step of congestion window increase at Congestion Avoidance\n\tbbr                       sctpBBR\n",
                1,
            ),
            (
                "\tdefer a.log.Debugf(\"[%s] writeLoop exited\", a.name)\n",
                "\tdefer a.log.Debugf(\"[%s] writeLoop exited\", a.name)\n\tdefer a.bbr.stopPacer()\n",
                1,
            ),
            (
                "\t\tfor _, raw := range rawPackets {\n\t\t\tisAbortPacket := len(raw) > int(commonHeaderSize) && raw[commonHeaderSize] == byte(ctAbort)\n",
                "\t\tfor _, raw := range rawPackets {\n\t\t\tisAbortPacket := len(raw) > int(commonHeaderSize) && raw[commonHeaderSize] == byte(ctAbort)\n\t\t\tif !isAbortPacket && !a.bbr.pacePacket(raw, a.MTU(), a.closeWriteLoopCh) {\n\t\t\t\tbreak loop\n\t\t\t}\n",
                1,
            ),
            (
                "\t\trawPackets = a.gatherDataPacketsToRetransmit(rawPackets, &budgetUnits, &consumed)\n\t\trawPackets = a.gatherOutboundDataAndReconfigPackets(rawPackets, &budgetUnits, &consumed)\n\t\trawPackets = a.gatherOutboundFastRetransmissionPackets(rawPackets, &budgetUnits, &consumed)\n\n\t\t// control traffic shouldn't be limited.\n\t\trawPackets = a.gatherOutboundSackPackets(rawPackets)\n\t\trawPackets = a.gatherOutboundForwardTSNPackets(rawPackets)\n",
                "\t\t// Send control/SACK packets ahead of paced DATA batches.\n\t\trawPackets = a.gatherOutboundSackPackets(rawPackets)\n\t\trawPackets = a.gatherOutboundForwardTSNPackets(rawPackets)\n\t\trawPackets = a.gatherDataPacketsToRetransmit(rawPackets, &budgetUnits, &consumed)\n\t\trawPackets = a.gatherOutboundDataAndReconfigPackets(rawPackets, &budgetUnits, &consumed)\n\t\trawPackets = a.gatherOutboundFastRetransmissionPackets(rawPackets, &budgetUnits, &consumed)\n",
                1,
            ),
            (
                "\t\t\tnBytesAcked := len(chunkPayload.userData)\n",
                "\t\t\tnBytesAcked := len(chunkPayload.userData)\n\t\t\ta.bbr.onChunkAcked(chunkPayload.tsn, nBytesAcked, chunkPayload.nSent, chunkPayload.since, now, uint32(a.inflightQueue.getNumBytes()), a.MTU())\n",
                1,
            ),
            (
                "\t\t\t\tnBytesAcked := a.inflightQueue.markAsAcked(tsn)\n",
                "\t\t\t\tnBytesAcked := a.inflightQueue.markAsAcked(tsn)\n\t\t\t\ta.bbr.onChunkAcked(chunkPayload.tsn, nBytesAcked, chunkPayload.nSent, chunkPayload.since, now, uint32(a.inflightQueue.getNumBytes()), a.MTU())\n",
                1,
            ),
            (
                "\t// Update congestion control parameters\n\tif a.CWND() <= a.ssthresh { //nolint:nestif\n",
                "\t// BBR manages cwnd in handleSack.\n\treturn\n\tif a.CWND() <= a.ssthresh { //nolint:nestif\n",
                1,
            ),
            (
                "\t\t\t\tif c.missIndicator == 3 {\n",
                "\t\t\t\tif c.missIndicator == 3 {\n\t\t\t\t\ta.bbr.onLoss(tsn, a.MTU(), a.SRTT(), a.setCWND)\n",
                1,
            ),
            (
                "\t\t\t\t\t\ta.ssthresh = max32(a.CWND()/2, 4*a.MTU())\n\t\t\t\t\t\ta.setCWND(a.ssthresh)\n",
                "\t\t\t\t\t\t// BBR handles loss above without halving cwnd.\n",
                1,
            ),
            (
                "\tif err = a.finishAcknowledgement(selectiveAckChunk, result); err != nil {\n\t\treturn err\n\t}\n",
                "\tif err = a.finishAcknowledgement(selectiveAckChunk, result); err != nil {\n\t\treturn err\n\t}\n\ta.bbr.onSackFinished(time.Now(), uint32(a.inflightQueue.getNumBytes()), a.CWND(), a.MTU(), a.SRTT(), a.setCWND)\n",
                1,
            ),
            (
                "\ta.inflightQueue.pushNoCheck(chunkPayload)\n",
                "\tpriorInflight := uint32(a.inflightQueue.getNumBytes())\n\ta.inflightQueue.pushNoCheck(chunkPayload)\n\ta.bbr.onChunkSent(chunkPayload.tsn, len(chunkPayload.userData), priorInflight, chunkPayload.since, a.CWND(), a.MTU(), a.SRTT())\n",
                1,
            ),
            (
                "\t\ta.ssthresh = max32(a.CWND()/2, 4*a.MTU())\n\t\ta.setCWND(a.MTU())\n",
                "\t\ta.bbr.onTimeout(a.MTU(), a.SRTT(), a.setCWND)\n",
                1,
            ),
            (
                "\t\tchunk.retransmit = true\n\t\tmarked = true\n\t\ta.rackRemove(chunk)\n",
                "\t\tchunk.retransmit = true\n\t\tmarked = true\n\t\ta.rackRemove(chunk)\n\t\ta.bbr.onLoss(chunk.tsn, a.MTU(), a.SRTT(), a.setCWND)\n",
                1,
            ),
            (
                "func (a *Association) tlrBeginLocked() {\n",
                "func (a *Association) tlrBeginLocked() {\n\treturn // BBR pacer already prevents unpaced bursts.\n",
                1,
            ),
        ]
        for old, new, expected in sctp_patches:
            count = assoc.count(old)
            if count != expected:
                sys.exit(f"expected {expected} occurrence(s) of {old!r} in association.go, found {count}")
            assoc = assoc.replace(old, new)
        assoc_path.write_text(assoc, encoding="utf-8")

        modfile = temp / "go.mod"
        shutil.copyfile(root / "go.mod", modfile)
        shutil.copyfile(root / "go.sum", temp / "go.sum")
        subprocess.run(
            [
                "go", "mod", "edit", f"-modfile={modfile}",
                f"-replace={pion_module}={pion}",
                f"-replace={sctp_module}={sctp_dir}",
            ],
            cwd=root, env=environment, check=True,
        )
        if sys.argv[1] == "desktop":
            version = subprocess.check_output(
                ["go", "list", "-m", "-f", "{{.Version}}", "github.com/egoist/mygo"],
                cwd=root, env=environment, text=True,
            ).strip()
            # MyGo carries GOFLAGS into the app build and merges its production tags.
            environment["GOFLAGS"] = (
                f'{environment.get("GOFLAGS", "")} "-modfile={modfile}" -tags=desktop,uulink_quic'
            ).strip()
            return subprocess.run(
                ["go", "run", f"github.com/egoist/mygo/cmd/mygo@{version}", "build", *sys.argv[2:]],
                cwd=root, env=environment,
            ).returncode
        tags = "uulink_quic,integration" if sys.argv[1] == "test" else "uulink_quic"
        return subprocess.run(
            ["go", sys.argv[1], f"-modfile={modfile}", f"-tags={tags}", *sys.argv[2:]],
            cwd=root, env=environment,
        ).returncode


if __name__ == "__main__":
    sys.exit(main())
