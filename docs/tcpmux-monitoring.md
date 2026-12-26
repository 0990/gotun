# TCPMux 第一阶段使用说明

这版保留轮询、连接池大小、拥塞控制和 Yamux 窗口。目标是用两端的观测数据判断卡顿是否集中在几条连接上。[本地验收报告](tcpmux-acceptance.md) 记录了实验条件和局限。

## 部署与回退

1. 在与目标机器匹配的构建环境执行 `go build -o gotun ./cmd`。保留旧二进制和现有配置。先在一对低风险的客户端和出口上升级，重启会中断当前连接。
2. 合并以下字段到已有的 `app.yaml`，不要覆盖原有管理配置。例子假设 Prometheus 在本机抓取。远程抓取请使用可达的内网地址，并限制来源，这个端口也提供 pprof。
3. 按原有服务方式重启。等隧道连接建立，至少过两个采样周期后检查 `curl -fsS http://127.0.0.1:6060/metrics | grep '^gotun_tcpmux_'`。
4. Prometheus 建议每 15 秒抓取一次。Grafana 选择导入 [grafana-tcpmux.json](grafana-tcpmux.json)，绑定 Prometheus 数据源，筛选实例与隧道。现有帧探测需两端兼容且已启用帧头。没有帧探测时，相关面板为空。
5. 单独停用新采集时设置 `tcpmux_metrics_disabled: true` 并重启。保留其余 Prometheus 指标。若要完全回退，恢复旧程序和配置。

```yaml
metrics_listen: "127.0.0.1:6060"
tcpmux_metrics_disabled: false
tcpmux_metric_slots: 10
```

`metrics_listen` 为空时不开启采样。已启用监控的实例升级后默认只增加汇总指标。槽位明细默认 0，取值限制在 0 到 64，设置 10 表示额外暴露拨出槽位 0 到 9，不改变连接池大小。接收端只导出汇总。

## 看板怎么读

- 先按实例确认 Prometheus 抓取成功率和样本数。若每 15 秒抓取一次，连续 5 分钟通常应有 20 条 `up` 样本。目标消失时可能没有失败记录，不能仅凭成功率判断数据完整。
- 先看有效采样连接数和底层连接总数是否一致。Linux 在后台每 2 秒采样一次，失败或样本过期时停止输出该连接的内核读数。非 Linux 仍提供逻辑流、流量和探测，TCP_INFO 缺测会记录为 `unsupported`。
- 对照同一时段的帧探测 P95、失败次数、业务活跃流和收发速度，找出变慢的拨出槽位。打开耗时只覆盖取流到打开结束。探测耗时从取得逻辑流、开始帧握手到探测结束。两者均不能替代真实用户的请求耗时。
- 下载时看出口服务器向客户端发送的那段 TCP，通常是出口的 `accept`。中转时每个 TCP 分段分别看。客户端的发送积压和重传主要说明上行，不能直接推断下行。
- 只有个别槽位反复变慢、其余同时正常，值得进一步测试连接选择。全部变慢时，先排查共享出口、线路与主机负载。保留重连、测速、路由变更和真实请求日志的时间点，至少观察两个晚高峰。
- 同一隧道的多组同方向连接会一起汇总。两端名称按各自本地配置，不能按同名或相同槽号直接配对。压测工具只在本机隔离网络内通过 TCP 两端地址配对，生产环境没有新增握手字段。

## 指标口径

以下指标统一加前缀 `gotun_tcpmux_`。常规标签是 `tunnel`、`side`（拨出 dial 或接收 accept）与 `slot`（汇总 all 或本地数字槽号）。汇总和明细不能再相加。Gauge 随会话消失，Counter 和 Histogram 在进程内跨重连累计。只记录本地隧道名、有限类别和有上限的槽号。

| 指标 | 类型 | 含义 |
| --- | --- | --- |
| connections / sampled_connections | Gauge | 底层连接总数 / 最近一次成功且不超过 6 秒的连接数 |
| active_streams / pending_opens | Gauge | 拨出端存活流数 / 已选中正在打开的流数。按 purpose 区分 business、probe、bandwidth |
| open_duration_seconds | Histogram | 按 tunnel、purpose、result 统计，包含连接池等待 |
| probe_duration_seconds | Histogram | 按 tunnel、slot、result 统计帧探测。打开失败单独计入打开耗时。result 为 success 或 error |
| received_bytes_total / sent_bytes_total | Counter | StatsConn 读写字节，包含协议与探测开销，定期及关闭时累计 |
| tcp_srtt_seconds / tcp_cwnd_segments | Gauge | 有效连接的最大平滑 RTT（秒）/ 最小发送拥塞窗口（段） |
| tcp_notsent_bytes | Gauge | 内核尚未发送的字节之和，不含 Yamux 内部排队 |
| tcp_notsent_peak_bytes | Gauge | 最近 15 秒采样中单连接最大积压，短于采样周期的尖峰可能漏掉 |
| tcp_delivery_bytes_per_second | Gauge | 内核估计交付速率之和，受应用发送速度影响 |
| tcp_retransmitted_bytes_total | Counter | 同一连接连续有效读数的增量，首次采样建立基线。首次之前和关闭前最后一次采样以后的重传未计入 |
| last_sample_seconds | Gauge | 最近成功采样的 Unix 秒，汇总取已有成功记录中最早值 |
| sample_errors_total | Counter | 额外标签 reason 为 read 或 unsupported |
| session_closes_total | Counter | 底层 TCPMux 会话关闭次数，额外标签 reason 为有限关闭原因（如 active_close、expired、keepalive_timeout、open_error、write_timeout、conn_reset、peer_eof、goaway、io_error、protocol_error、unknown） |
| redial_total | Counter | 拨出槽运行期重拨次数，标签 tunnel、slot、result（success/error）、reason（成功时为触发原因，失败时为有限错误分类） |
| redial_duration_seconds | Histogram | 拨出槽单次重拨耗时（秒），标签 tunnel、slot、result |

Linux 下 `tcp_mux` 隧道底层连接默认设置 `TCP_NOTSENT_LOWAT = 131072`（128 KiB），可在 `in_proto_cfg` / `out_proto_cfg` 中通过 `notsent_lowat`（字节）覆盖；设为负数（如 `-1`）表示关闭并沿用系统默认。会话关闭日志和 Yamux 异常日志均绑定本地 `session_id`、拨出槽 `slot` / 代次 `gen`、会话退出错误 `session_err` 以及关闭前 `TCP_INFO` 与最后读写进展，但不把地址或会话 ID 放入指标标签。

积压及交付速率只在该组所有连接都支持且有效时输出。内核未提供的扩展字段保留空白。排查空图时同时查看 `up`、采样覆盖、抓取周期和当前过滤条件。历史累计序列在隧道更名或删除后可能保留至进程重启。

## 复现实验

在仓库根目录运行，依赖 Linux、项目所需 Go 工具链、bash、Python 3、iproute2 和允许非特权用户创建网络命名空间的环境。丢包实验还需 iptables 的 statistic 模块。延迟和限速需要 prio、u32 与 netem。脚本每轮在独立的 `unshare -Urn` 环境内操作回环接口，隔离失败就退出。

```bash
go test -race ./tun/...
LAB_DOWNLOADS=0 LAB_SHORT=off bash scripts/tcpmux-lab.sh clean
LAB_DOWNLOADS=10 LAB_MIBPS=16 bash scripts/tcpmux-lab.sh clean
LAB_DURATION=42s LAB_MIBPS=32 bash scripts/tcpmux-lab.sh clean > clean.jsonl
LAB_DURATION=42s LAB_MIBPS=32 bash scripts/tcpmux-lab.sh loss > loss.jsonl
LAB_DURATION=42s bash scripts/tcpmux-lab.sh delay
LAB_DURATION=42s bash scripts/tcpmux-lab.sh limit
LAB_DURATION=10s LAB_ROUNDS=6 bash scripts/tcpmux-lab.sh compare > compare.jsonl
LAB_DURATION=18s LAB_SCRAPE_INTERVAL=15s LAB_ROUNDS=4 GOMAXPROCS=4 taskset -c 4,6,8,10 bash scripts/tcpmux-lab.sh compare
```

最后一条为可选的固定 CPU 对照，按本机可用核心调整编号。默认不抓取。设置 `LAB_SCRAPE_INTERVAL` 后，两组在隔离网络中按该间隔请求本机 HTTP 指标并读完响应，首次抓取在一个周期后，周期须小于单轮时长。关闭组提供 Go 与进程指标，开启组另含 TCPMux。JSON 中的 `scrapes` 是该轮完成的抓取次数。进程 CPU 包含本地 HTTP 客户端，实验不含跨机链路、线上其他隧道和 Prometheus 入库成本。

也可以在其他系统交叉编译 `GOOS=linux CGO_ENABLED=0 go test -c ./tun -o tun.test`，将相同架构的测试程序复制到 Linux，赋予执行权限后通过 `LAB_BIN=/绝对路径/tun.test` 跳过脚本编译。

每轮默认 12 秒、10 条连接、1 个不限速下载，每 200 ms 发一个单字节往返请求，读超时默认 2 秒，可通过 `LAB_TIMEOUT=8s` 放宽。可通过 LAB_DOWNLOADS 设置 0 到 10 个下载，LAB_MIBPS 限制每条下载的应用发送速度，0 表示不限速。丢包模式只给槽 0 的服务端发包设置 3% 随机丢包，delay 增加 100 ms 单向延迟，limit 设为 10 Mbit/s。compare 交替运行监控关闭与开启，LAB_ROUNDS 表示对照组数。

终端显示每槽结果，标准输出每轮一行 JSON。Requests 包含失败，Timeouts 是 Failed 中被识别为超时的次数。旧版记录没有 Timeouts 时，无法仅凭失败数判断超时。P50ms 和 P95ms 只用成功样本。没有成功请求时忽略这两列。关闭监控时忽略采样相关列。进程 CPU 以单核为 100%，包含本机两端与压测器。压测以固定时长传输字节，数据只走回环，不写下载文件。流计数异常、无下载数据、采样不足或断开会使测试报错。脚本会提示失败请求、模拟信号未出现、吞吐下降超过 3% 或进程 CPU 增量超过 2 个百分点等情况。设置 `LAB_STRICT=1` 可让这些检查失败时返回非零状态。网络效果与性能预算需要结合多轮数据判读。
