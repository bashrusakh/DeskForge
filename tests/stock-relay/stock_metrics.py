"""Measure isolated official-client E2E traffic on its Docker bridge."""
import collections
import contextlib
import getpass
import json
import os
from pathlib import Path
import signal
import subprocess
import tempfile
import threading
import time

SERVER_IP="172.31.97.1"


def proc_stats(pid):
    fields=Path(f"/proc/{pid}/stat").read_text().rsplit(")",1)[1].split()
    rss=int(next(l.split()[1] for l in Path(f"/proc/{pid}/status").read_text().splitlines()
                 if l.startswith("VmHWM:")))
    return {"cpu_seconds":(int(fields[11])+int(fields[12]))/os.sysconf("SC_CLK_TCK"),
            "rss_peak_kib":rss}


def traffic(pcap):
    fields=["frame.time_epoch","frame.len","ip.src","ip.dst",
            "tcp.srcport","tcp.dstport","udp.srcport","udp.dstport"]
    result=collections.defaultdict(lambda:{"bytes":0,"packets":0})
    bins=collections.defaultdict(collections.Counter)
    command=["tshark","-n","-r",str(pcap),"-T","fields"]
    for field in fields:
        command.extend(("-e",field))
    rows=subprocess.check_output(command,text=True)
    for row in rows.splitlines():
        stamp,length,src,dst,ts,td,us,ud=row.split("\t")
        sport,dport=(ts,td) if ts else (us,ud)
        if src==SERVER_IP:
            direction,port="tx",sport
        elif dst==SERVER_IP:
            direction,port="rx",dport
        else:
            continue
        if port not in {"21115","21116","21117","21118","21119"}:
            continue
        component="hbbr" if port in {"21117","21119"} else "hbbs"
        name=f"{component}/{port}/{'tcp' if ts else 'udp'}/{direction}"
        result[name]["bytes"]+=int(length)
        result[name]["packets"]+=1
        bins[name][int(float(stamp))]+=int(length)
    for key in result:
        result[key]["peak_bytes_per_1s_bucket"]=max(bins[key].values())
    assert any(k.startswith("hbbs/") for k in result),result
    assert any(k.startswith("hbbr/21117/") for k in result),result
    return dict(result)


@contextlib.contextmanager
def capture(relay):
    bridge="br-"+subprocess.check_output(
        ["docker","network","inspect","-f","{{.Id}}","relay-e2e"],text=True
    ).strip()[:12]
    with tempfile.TemporaryDirectory() as tmp:
        pcap=Path(tmp)/"traffic.pcap"
        log=Path(tmp)/"capture.log"
        with log.open("w") as err:
            proc=subprocess.Popen(["sudo","-n","tcpdump","-i",bridge,"-n","-U","-s","96",
                                   "-Z",getpass.getuser(),"-w",str(pcap),
                                   "(tcp portrange 21115-21119 or udp port 21116)"],
                                  stdout=subprocess.DEVNULL,stderr=err)
            try:
                for _ in range(100):
                    if "listening on" in log.read_text():
                        break
                    if proc.poll() is not None:
                        raise RuntimeError(log.read_text())
                    time.sleep(.05)
                else:
                    raise RuntimeError("packet capture not ready")
                yield
            finally:
                if proc.poll() is None:
                    proc.send_signal(signal.SIGINT)
                    proc.wait(timeout=15)
                print(log.read_text(),flush=True)
        assert proc.returncode==0,proc.returncode
        assert "0 packets dropped by kernel" in log.read_text()
        print(json.dumps({"test":"stock_network","relay":relay,
                          "stock_client":os.environ["VERSION"],
                          "captured_bytes_kind":"Linux bridge frame lengths; offloads may affect packet counts",
                          "traffic":traffic(pcap)},sort_keys=True),flush=True)
