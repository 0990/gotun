#!/usr/bin/env bash
# 在临时网络命名空间内运行，不修改宿主机路由、队列和防火墙。
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -f "$tmp/tun.test" "$tmp/log" "$tmp/results"; rmdir "$tmp"' EXIT
if [[ -z ${LAB_BIN:-} ]]; then
    go test -c ./tun -o "$tmp/tun.test"
    LAB_BIN="$tmp/tun.test"
fi
export LAB_MODE=${1:-clean} LAB_DURATION=${LAB_DURATION:-12s}
export LAB_DOWNLOADS=${LAB_DOWNLOADS:-1} LAB_SHORT=${LAB_SHORT:-on}
export LAB_TIMEOUT=${LAB_TIMEOUT:-2s}
export LAB_MIBPS=${LAB_MIBPS:-0} GOTUN_LAB=1
rounds=${LAB_ROUNDS:-1}
[[ $rounds =~ ^[1-9][0-9]*$ ]] || exit 2
run_lab() {
    export LAB_METRICS=$1
    # 仅槽 0 的发送端使用 19876，其余连接使用 19877。
    unshare -Urn bash -euc '
        ip link set lo up
        case "$LAB_MODE" in
            clean|compare) ;;
            loss)
                iptables -A INPUT -i lo -p tcp --sport 19876 -m statistic --mode random --probability 0.03 -j DROP ;;
            delay|limit)
                tc qdisc add dev lo root handle 1: prio bands 3 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0
                if [[ $LAB_MODE == delay ]]; then
                    tc qdisc add dev lo parent 1:3 netem delay 100ms
                else
                    tc qdisc add dev lo parent 1:3 netem rate 10mbit limit 100
                fi
                tc filter add dev lo protocol ip parent 1: prio 1 u32 match ip protocol 6 0xff match ip sport 19876 0xffff flowid 1:3 ;;
            *) echo "支持 clean、compare、loss、delay、limit" >&2; exit 2 ;;
        esac
        "$1" -test.v -test.run="^TestTCPMuxLab$" -test.timeout=15m
        if [[ $LAB_MODE == loss ]]; then iptables -nvL INPUT >&2; fi
    ' bash "$LAB_BIN" >"$tmp/log" 2>&1 || { cat "$tmp/log" >&2; exit 1; }
    grep 'GOTUN_RESULT ' "$tmp/log" | sed 's/^.*GOTUN_RESULT //' | tee -a "$tmp/results"
}
for ((i=0; i<rounds; i++)); do
    if [[ $LAB_MODE == compare ]]; then
        if ((i % 2)); then run_lab on; run_lab off; else run_lab off; run_lab on; fi
    else
        run_lab on
    fi
done
python3 - "$tmp/results" <<'PY'
import json, os, statistics, sys
rows = [json.loads(line) for line in open(sys.argv[1])]
def median(on, field):
    return statistics.median(row[field] for row in rows if row['metrics'] == on)
issues = []
if rows[0]['mode'] == 'compare':
    base = median(False, 'MiBps')
    if base:
        change = (median(True, 'MiBps') / base - 1) * 100
        print(f"吞吐变化 {change:+.2f}%", file=sys.stderr)
        if change < -3:
            issues.append("吞吐下降超过 3%")
    cpu_delta = median(True, 'cpu_pct') - median(False, 'cpu_pct')
    print(f"进程 CPU 增量 {cpu_delta:+.2f} 个百分点", file=sys.stderr)
    if cpu_delta > 2:
        issues.append("进程 CPU 增量超过 2 个百分点")
for row in rows:
    if any(s['Failed'] for s in row['slots']):
        issues.append("出现失败的小请求")
    if not row['metrics']: continue
    slots = row['slots']
    if row['downloads']:
        if any(s['DownloadBytes'] <= 0 for s in slots[:row['downloads']]):
            issues.append("部分下载未收到数据")
        if row['mode'] == 'loss' and not slots[0]['RetransBytes']:
            issues.append("槽 0 未观测到重传")
        if row['mode'] == 'delay' and slots[0]['MaxRTTms'] < 80:
            issues.append("槽 0 平滑 RTT 未达到 80 ms")
        # 发送速率低于 10 Mbit/s 时，内核发送队列可以为空。
        cap = row['rate_limit_mibps']
        overloaded = cap == 0 or cap * (1 << 20) * 8 > 10_000_000
        if row['mode'] == 'limit' and overloaded and not slots[0]['MaxQueued']:
            issues.append("槽 0 未采到发送积压")
    print(f"下载 {row['MiBps']:.2f} MiB/s，进程 CPU {row['cpu_pct']:.2f}%，失败 {sum(s['Failed'] for s in slots)}/{sum(s['Requests'] for s in slots)}", file=sys.stderr)
    print("槽位  请求数  超时数  成功 P95(ms)  最大发送积压(B)  重传(B)", file=sys.stderr)
    for s in slots:
        p95 = f"{s['P95ms']:.3f}" if s['Requests'] > s['Failed'] else '-'
        timeouts = s.get('Timeouts', '-')
        print(f"{s['Slot']:4} {s['Requests']:6} {timeouts:>6} {p95:>12} {s['MaxQueued']:15} {s['RetransBytes']:10}", file=sys.stderr)
if issues:
    print("需复核 · " + "，".join(dict.fromkeys(issues)), file=sys.stderr)
    if os.getenv('LAB_STRICT') == '1':
        sys.exit(1)
PY
