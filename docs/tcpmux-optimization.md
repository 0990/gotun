# gotun TCPMux 多路复用优化建议

**设计提案 · 2026-12-22**　以 [4a315fc](https://github.com/0990/gotun/tree/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44) 为基线。写作时本地 HEAD 为 `71ca0d8`，部分采集和测速功能仅见于基线版本。下文的调度策略、配置和新增指标均为建议，尚未实现。

当一个下载占满底层 TCP 连接时，把新来的小请求分到更空闲的连接，能否降低等待时间并保住下载吞吐？建议先测量每条连接的负载，再在固定大小的池中对比轮询和二选一调度。第一轮保持 TCP 拥塞控制、Yamux 窗口大小和连接数不变。

## 1. 现状和证据

某次晚高峰的 18 分钟内，一条直连隧道有 32/419 次帧探测超时，另一条中转隧道为 0/421。前者到固定运营商样本的 ICMP 丢包率却为 0%。两条线路经过的节点和传输协议不同，这组数据只能定位体验差异，无法单独证明复用导致了阻塞。

| 层次 | 基线代码与行为 | 诊断意义 |
| --- | --- | --- |
| 选路 | [route_quality_probe.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/route_quality_probe.go) 对路由成员独立发起 HTTPS 请求 | 小文件耗时包含代理协商、TLS 和响应体，不能换算为持续带宽 |
| 选连接 | [output.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/output.go#L149-L267) 中业务、帧探测和测速共用连接池，轮询可用槽位 | 三类流量可能共用一条 TCP，也可能落在不同连接。必须记录实际槽位才能关联 |
| 传输 | [output_tcp_mux.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/output_tcp_mux.go) 在每条 TCP 上建立一个 Yamux 会话，单流窗口上限 6 MiB | 同一 TCP 内的丢段可能阻塞后续字节交付，影响其他流。单独扩大逻辑流窗口无法消除这种等待 |
| 生命周期 | [output_stream_maker_container.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/output_stream_maker_container.go) 的 `SetMaker` 会关闭旧会话 | 仅因变慢就替换会话会中断已有流，应先暂停分配再排空 |

现有 `gotun_output_pool_get_total` 是只有 `idx` 标签的 Gauge，在 `OpenStream` 前递增，池重建还会重置。它无法表示某个隧道当前的活跃流数。`gotun_stream_open_duration_seconds` 也只按 `status` 聚合，不能从中反推出单条连接的负载。

## 2. 第一阶段，补齐观测

### 2.1 在正确的一端观察 TCP

下载方向的发送端最重要。直连时应在出口服务器采集向客户端发送的 socket，中转时按实际 TCP 分段分别采集。客户端本地的发送窗口和重传数描述其发送方向，不能用来代替远端下行数据。客户端同时记录收包速率、探测延迟、卡顿和实际业务耗时。

- 在 [output_tcp.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/output_tcp.go) 包装 `StatsConn` 前保留底层 TCP 的采样能力，在 [input_tcp.go](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/tun/input_tcp.go) 接收会话时做同样处理。每个底层 socket 只注册一次。
- Linux 上使用 `TCPConn.SyscallConn().Control` 和 [unix.GetsockoptTCPInfo](https://pkg.go.dev/golang.org/x/sys/unix#GetsockoptTCPInfo)。文件描述符只在回调内使用。指标来源见 [Linux TCP_INFO 定义](https://github.com/torvalds/linux/blob/master/include/uapi/linux/tcp.h)。按平台隔离实现，读取失败或字段不支持时标记缺测，转发继续运行。
- 建议每 2 秒在后台采样并缓存，Prometheus 每 15 秒读取。记录区间峰值和累计增量，避免漏掉短时拥塞。采样不得持有池锁执行系统调用，不在每次取流或读写时查内核。
- 本地池可按 `tunnel,slot` 定位。服务端接收的连接未必知道客户端槽位，第一版按本地隧道和方向聚合。需要精确配对时另行设计双方兼容的会话标识，不凭相同槽号拼接两端。

### 2.2 建议新增的指标

| 指标 | 类型 | 口径 |
| --- | --- | --- |
| `gotun_tcpmux_active_streams` | Gauge | 每槽当前存活的逻辑流，区分业务、帧探测和测速 |
| `gotun_tcpmux_pending_opens` | Gauge | 选中后尚未完成打开的请求数 |
| `gotun_tcpmux_open_duration_seconds` | Histogram | 从请求分配到打开完成，按隧道、用途和结果汇总 |
| `gotun_tcpmux_tcp_srtt_seconds` | Gauge | 平滑 RTT，微秒换算为秒 |
| `gotun_tcpmux_tcp_cwnd_segments` | Gauge | 发送端拥塞窗口，按段计。估算字节窗口时乘以发送 MSS |
| `gotun_tcpmux_tcp_notsent_bytes` | Gauge | 已交给内核但尚未发出的字节，不含 Yamux 内部队列 |
| `gotun_tcpmux_tcp_retransmitted_bytes_total` | Counter | 按同一 socket 前后两次重传字节读数的差值累计 |
| `gotun_tcpmux_tcp_delivery_bytes_per_second` | Gauge | 内核交付速率估计。发送端受应用发送速率限制时不能解释为链路上限 |
| `gotun_tcpmux_sample_errors_total` | Counter | 按有限错误类别统计，配合最后成功采样时间判断数据新鲜度 |

默认只导出隧道级汇总，按需为固定数量的客户端槽位开启明细。禁止用临时端口、目标域名、流 ID、连接代次或错误全文作为长期标签。重连时初始化新基线，旧连接的末次读数不能与新连接相减。槽位回收后清理 Gauge，累计量保持单调。

## 3. 第二阶段，改进连接选择

### 3.1 固定池大小，对比轮询与二选一

建议增加可选策略 `round_robin` 和 `p2c`，保持轮询为默认值。第一版仅对 TCPMux 生效。以已有 10 条连接为例，选择流程如下。

1. 保留当前的连接补建逻辑。排除已关闭、已过期和正在排空的会话。没有候选时走原有的有界等待，只有一条时直接使用。
2. 从可用连接中随机选两个不同槽位。优先选择没有持续积压的一条，再比较 `active_streams + pending_opens`。若相同，随机打破平局。空闲连接缺乏新鲜 RTT 样本时保留被选机会。
3. 选中后先预占 pending，再释放锁执行 `OpenStream`。成功后转为 active，失败时撤销预占。用一次性释放保护处理重复 Close、异常断开和会话关闭。
4. 每次换连接更新内部代次。迟到的打开失败只能使原会话失效，旧流的 Close 也只能扣减原会话的计数。当前只按 `idx` 调用 `invalidateMaker` 的路径需要一并核对。
5. 第一轮只让业务流参与新策略。帧探测按独立游标轮询各槽并记录命中位置，避免坏连接因无人选择而从观测中消失。测速流单独标记，避免大流量压测污染普通业务统计。

首版可先只比较流数，把积压判断作为第二个实验。单条下载也可能占满连接，所以要同步观察排队和小请求尾延迟。若增加积压判断，使用同一连接的近期基线、连续异常窗口和恢复冷却，避免单次 RTT 波动触发反复切换。

### 3.2 后续实验

| 实验 | 做法 | 风险与边界 |
| --- | --- | --- |
| 大流量隔离 | 对明确区分入口的场景，试验交互、普通、批量三类池，10 条连接可先按 3/5/2 分配，允许空闲容量借用 | 建流前未必知道大小，默认走普通池。已有流不迁移，避免固定分组浪费容量 |
| 动态连接池 | 连续多窗口排队再扩容，长时间空闲才缩容，设置上下限和冷却期 | 先停止给待回收会话分新流，活跃数和预占数均归零后再关闭。不能用不断重连缓解暂时拥塞 |
| QUIC 对照 | 同节点、同目标、同时间段交替测试，记录吞吐、短请求 P95、失败率和 CPU | 不同 QUIC 流可独立交付，仍共享拥塞控制和带宽。单独评估 UDP 限速或丢包 |

## 4. Grafana 接入顺序

1. **先复用已有看板。** 通过内网采集 `/metrics`，从基线版本取得 [grafana-tunnel-quality.json](https://github.com/0990/gotun/blob/4a315fcc5ba08a99d578e6ba588bbff42cd4aa44/docs/grafana-tunnel-quality.json)。它已有帧探测状态、失败比例、平均 RTT、完整链路异常比例和下载耗时 P95。该版本的指标端口还提供 pprof，限制访问来源。
2. **增加同一时间轴的三组曲线。** 上排放 TCP Echo P95、卡顿次数、HTTPS 失败和慢请求，中排放业务下行、活跃流和发送积压，下排放发送端 RTT、CWND 和重传。标注路由切换、重连、测速和策略变更。缺测保留空白。
3. **按需补充系统视角。** [Grafana Beyla](https://grafana.com/docs/beyla/latest/configure/export-data/) 可用 eBPF 采集 TCP RTT、重传和收发字节。[prometheus_ss_exporter](https://github.com/cherusk/prometheus_ss_exporter) 可短期核对单连接 CWND 和交付速率，使用前先限制 flow 标签规模。两者都需要结合 gotun 内部信息才能知道某个逻辑流选中了哪个槽位。

以下示例沿用现有指标。`gotun_link_window` 已是滚动 5 分钟结果，面板直接取值。TCP 隧道的 `hop` 表示帧探测，`echo` 表示隧道回显。`service`、`name` 和 `tunnel` 分属不同指标族，关联时统一变量并保留实例维度。

```promql
# TCP 隧道 Echo P95，单位毫秒。过滤超过一分钟没有新样本的序列。
gotun_link_window{series="echo",stat="p95_ms",tunnel=~".*tcpmux.*"}
  and on(job,instance,tunnel,series)
  (time() - gotun_link_window{series="echo",stat="last_sample_seconds"} < 60)
```

```promql
# 客户端 SOCKS5X 入口交付给应用的下行，单位 bit/s。只取一侧，避免重复计算。
8 * sum by (job, instance, name) (
  rate(gotun_conn_bytes_downlink_total{io=~"socks5x@.*",name=~".*tcpmux.*"}[2m])
)
```

下行计数可能包含经过同一入口的探测流量。要区分业务与合成测试，需按实际流量来源单独计数。主机级 `RetransSegs` 只能作为背景，不能归因给某条隧道。

## 5. 验证、上线和回退

- **先记录基线。** 用固定客户端、出口、目标和文件大小，在空闲、单下载、四并发下载、下载叠加短请求四种负载下交替运行两种策略。为每条线路保留同样的池大小和拥塞控制。每组建议至少 30 轮，覆盖两个晚高峰。单列超时、失败和样本数。
- **分开衡量等待和吞吐。** 记录首字节时间、短请求总耗时 P50/P95、文件字节数除以总耗时、重传、CPU 和内存。另算首字节之后的正文速率时，剔除无效时长并注明单位。
- **建议试运行门槛。** 混合负载下短请求 P95 至少下降 20%，下载吞吐中位数下降不超过 5%，失败率不升高。样本不足或结果波动过大时继续观察。门槛用于首轮对照，不代表已达到的性能。
- **测试并发和故障。** 覆盖单槽、池全空、采样失败、重建竞态、重复 Close、服务关闭、慢连接恢复。运行 `go test -race ./tun/...`。确认计数归零、旧代次不会关闭新连接、无采样协程泄漏。
- **逐步启用。** 先仅采样，再记录模拟选择但仍按轮询转发，最后只在一条低风险隧道启用 P2C。回退时恢复轮询并停止新的排空操作，已有流自然结束。若现有配置重载会重建隧道，先实现独立策略开关再进行在线切换。
