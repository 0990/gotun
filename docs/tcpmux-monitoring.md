# TCPMux 动态连接池与监控

## 设置连接数

普通隧道在管理后台「高级设置」填写出口最小、最大连接数。frpc 的入口也会拨出，两个方向各有自己的池。接收侧无需调整。以下为拨出侧扩展配置的 JSON 内容。

```json
{"mux_min_conn":2,"mux_max_conn":50,"frame_header_enable":true}
```

- 启动时只预建最小连接数。最大值约束底层连接，不限制逻辑流数量。池满后仍可复用就绪连接。
- 只配置 `mux_conn: 10` 的旧隧道继续固定使用 10 条。试用动态模式时改为两个新字段。设为相同值即可恢复固定轮询。回退旧程序前还需把配置改回旧字段。
- 两端的帧头开关要一致。调整池大小不需要改变帧头、拥塞控制、Yamux 窗口或 `notsent_lowat`。

## 如何判断扩缩容

动态池按当前并发业务流数扩容，每秒检查大流量、拥塞与缩容条件。已有流保持在原连接上。固定池仍按轮询分配。

- **并发**。业务请求选中连接后立即预占一个名额，打开失败或流关闭时释放。存活但暂时空闲的长连接也占名额。帧探测和带宽测试不计入并发与业务载荷。每 4 个并发业务流需要一条底层连接，向上取整。取这个结果、最小连接数和大流量连接数加一三者的最大值，再按最大连接数封顶。默认池第 9 个并发流触发从 2 条扩到 3 条，100 个并发流的基础目标为 25 条。
- **建连**。优先恢复可用的排空连接。就绪数与建连中数量之和小于目标时立即异步补齐，每池最多并行拨号 4 条。新请求有可用连接就直接复用。建连完成后重新检查需求，扩容失败后按池从 1 秒开始指数退避，最长 30 秒，故障重拨单独统计。
- **分配**。单连接业务读写合计连续 2 秒达到 256 KiB/s 时标为大流量。优先选择普通连接，其次为大流量连接，再次为拥塞或 Ping 偏慢的连接。同等级选并发业务流最少的连接，平局轮询。帧探测与带宽测试轮询就绪连接。
- **主动探测**。动态池每秒对就绪及排空中的连接异步发起 Yamux Ping，每条连接最多一个调度 Ping 在途。测量包括本端发送排队和等待对端回包的时间。固定池不增加探测。原有 Yamux 保活独立运行。
- **降级和隔离**。以本次连接有效 Ping 的最低耗时为基线。在途或上次 Ping 超过 250 ms 且超过基线的 3 倍时，降低新业务分配优先级。连续两次偏慢、一次 Ping 出错，或耗时达到 750 ms 与基线 5 倍中的较大者时，在每秒巡检中隔离。连续两次正常后恢复。隔离不关闭连接，保留原有流。所有就绪连接都被隔离时，先尝试恢复未拥塞、未隔离的排空连接，无替代时仍可使用隔离连接。
- **拥塞**。Linux 下，发送队列非空且最近 2 秒没有写进展，或平滑 RTT 同时超过 200 ms 和该连接最低值的 3 倍并出现重传增长或拥塞窗口降到 2 段及以下，会标记该连接。所有就绪连接都处于拥塞或隔离状态时暂缓扩容。有监控时读取采样缓存，无监控时直接读取 TCP_INFO。缺测时仍可按业务压力扩缩容。拨出端的 TCP_INFO 只反映本段发送方向。
- **缩容**。需求持续低于就绪数 120 秒后，每秒至多选一条非大流量连接停止分配，优先选择已隔离的连接，同类中选流数少的连接。等所有逻辑流关闭且没有正在打开的流后再释放。已有流不迁移、不重放。负载反弹时优先恢复可用的排空连接。长连接可能让实际连接数长时间高于最小值。`auto_expire` 是独立的过期重建机制。

## 日志与看板

查看「TCPMux 连接池调整」日志中的 `tunnel`、`slot`、`gen`、`action`、`reason`、`ready`、`target`、`business`、`connecting`、`heavy`、`congested` 和 `isolated`。扩容失败记 Warn，暂缓扩容记 Debug，其余调整记 Info。看板的「拨出池 · 连接状态」和「拨出池 · 调整事件累计」可与开流延迟、帧探测、积压和重拨同屏对照。

| 动作 | 原因与含义 |
|---|---|
| grow / ready | concurrency、heavy 分别表示并发业务流和持续大流量触发扩容。ready 表示扩容成功 |
| grow_failed | timeout、refused 等拨号错误分类 |
| suppress | congestion 表示全池拥塞或隔离，limit 表示达到上限，暂缓事件每池每秒最多记录一次 |
| isolate | ping_slow 连续偏慢、ping_stall 严重卡顿、ping_error 探测失败 |
| recover | ping_ok 连续两次正常，解除隔离 |
| drain / retire | 低负载停止接收新流，排空后回收 |
| resume | 需求恢复或没有可用的就绪连接，重新分配新流 |

主动缩容在拨出端记为 `session_closes_total{reason="scale_down"}`。接收端可能仅看到对端关闭。不要将所有关闭都视为掉线。对照试验建议先保存固定连接数下的基线，然后只调整一条隧道。记录相同负载下的业务 P95/P99、超时、吞吐和平均连接数。[早期本地验收报告](tcpmux-acceptance.md) 只覆盖当时的固定连接池。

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

`metrics_listen` 为空时不导出监控指标。已启用监控的实例升级后默认只增加汇总指标。槽位明细默认 0，取值限制在 0 到 64，设置 10 表示额外暴露拨出槽位 0 到 9，不改变连接池大小。接收端只导出汇总。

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
| pool_connections | Gauge | 按 tunnel、state 汇总。min、max 为上下限，target 为受上下限约束的目标值，ready、connecting、draining、closing 为就绪、建连、排空、关闭中。heavy、congested、isolated 是就绪连接的子集，不可重复相加 |
| pool_events_total | Counter | 按 tunnel、action、reason 累计调整事件。各动作首次出现时创建序列，进程重启后清零 |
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
| session_closes_total | Counter | 底层 TCPMux 会话关闭次数，额外标签 reason 为有限关闭原因（如 active_close、scale_down、expired、keepalive_timeout、open_error、write_timeout、conn_reset、peer_eof、goaway、io_error、protocol_error、unknown） |
| redial_total | Counter | 拨出槽运行期重拨次数，标签 tunnel、slot、result（success/error）、reason（成功时为触发原因，失败时为有限错误分类） |
| redial_duration_seconds | Histogram | 拨出槽单次重拨耗时（秒），标签 tunnel、slot、result |

Linux 下 `tcp_mux` 隧道底层连接默认设置 `TCP_NOTSENT_LOWAT = 131072`（128 KiB），可在 `in_proto_cfg` / `out_proto_cfg` 中通过 `notsent_lowat`（字节）覆盖；设为负数（如 `-1`）表示关闭并沿用系统默认。会话关闭日志和 Yamux 异常日志均绑定本地 `session_id`、拨出槽 `slot` / 代次 `gen`、会话退出错误 `session_err` 以及关闭前 `TCP_INFO` 与最后读写进展，但不把地址或会话 ID 放入指标标签。

积压及交付速率只在该组所有连接都支持且有效时输出。内核未提供的扩展字段保留空白。排查空图时同时查看 `up`、采样覆盖、抓取周期和当前过滤条件。历史累计序列在隧道更名或删除后可能保留至进程重启。

## 复现实验

### 动态池单连接卡顿

在本地 TCP 回环上运行，无需修改系统网络。使用 3–6 条动态连接，第一条持续下载（发送上限 3 MiB/s），第二条在预热后暂停下行 6 秒，第三条保持正常。每 500 ms 同时发起 4 个 16 KiB 短请求，服务端等待 40 ms 后响应，读取时限 1 秒。clean 组全程不暂停。

```bash
GOTUN_PING_LAB=clean go test ./tun -run '^TestTCPMuxPingLab$' -count=1 -v
for warm in 3050ms 3250ms 3450ms 3650ms 3850ms; do
  GOTUN_PING_LAB=stall GOTUN_PING_WARM=$warm go test ./tun -run '^TestTCPMuxPingLab$' -count=1 -v
done
```

每轮统计故障窗口内 48 次请求的失败数、平均耗时和 P95（含失败），单列后 4 秒命中故障连接的次数。随后观察 5 秒内恢复分配及请求失败数。下载吞吐按整轮实收字节计算。与旧版比较时，在独立工作目录中将同一份 `tun/tcpmux_ping_lab_test.go` 放入旧版并运行相同命令。此实验模拟单连接下行停顿，不能代表整条线路拥塞或不限速下载的表现。

#### 一次本地对照结果

Linux 回环、Go 1.27.2，基线为 `5bc13cb`。按以上五个预热时长各运行一轮，同一时长的新旧版同时运行，使用不同的回环端口。

| 5 轮故障窗口合计 | 基线 | 主动探测 |
| --- | ---: | ---: |
| 短请求失败 / 总数 | 71 / 240 | 15 / 240 |
| 平均耗时（含失败） | 336 ms | 102 ms |
| 后 4 秒分配到故障连接的请求 / 总数 | 47 / 160 | 0 / 160 |
| 解除故障后 5 秒失败 / 总数 | 0 / 200 | 0 / 200 |
| 整轮下载均速 | 3.00 MiB/s | 3.00 MiB/s |

主动探测组的 15 次失败均发生在暂停后的前 2 秒。5 轮中仍有 4 轮的 P95 接近 1 秒读取时限。无故障对照各跑 1 轮，两组均为 0/48 失败，平均耗时均约 42 ms。

### Linux 固定池与监控开销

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
