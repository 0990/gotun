# Prometheus 指标说明

本文档列出 gotun 暴露的全部自定义 Prometheus 指标、含义、标签与常用查询示例。

`gotun_probe_*` 来自隧道帧探测。`gotun_route_probe_*` 来自智能路由的完整链路探测，覆盖启用完整链路的优先级故障转移和质量优先入口。[质量选路使用说明](route-quality.md)

## 暴露方式

- 端点：`GET /metrics`
- 监听地址由配置项 `metrics_listen` 指定（pprof 与 Prometheus 共用该地址，通过路径区分）。
  **为空则不开启监控**。配置示例：

  ```yaml
  metrics_listen: "127.0.0.1:6060"
  ```

- 同一地址下另有 pprof 调试端点：`/debug/pprof/*`。
- 除下表自定义指标外，`/metrics` 还会暴露 Go 运行时的默认指标（`go_*`、`process_*` 等）。

## 命名规范

所有自定义指标统一使用 `Namespace = "gotun"`，按业务划分子系统（Subsystem），
完整指标名 = `gotun_<subsystem>_<name>`。

| Subsystem | 含义 |
|---|---|
| `probe` | 链路质量探测 |
| `route_probe` | 智能路由完整链路探测 |
| `conn`  | 隧道流量字节计数 |
| `stream` | 多路复用流打开性能 |
| `output` | 底层连接池取流分布 |
| `tcpmux` | [TCPMux 连接级指标、采集配置与排查](tcpmux-monitoring.md) · [Grafana 看板](grafana-tcpmux.json) |

## 指标总览

| 指标名 | 类型 | 标签 | 说明 |
|---|---|---|---|
| `gotun_probe_rtt_ms` | Gauge | `service`, `output` | 滑动窗口内的平均探测 RTT（毫秒） |
| `gotun_probe_loss_ratio` | Gauge | `service`, `output` | 滑动窗口帧探测失败比例（0~1），不是 TCP 丢包率 |
| `gotun_probe_jitter_ms` | Gauge | `service`, `output` | 平均探测抖动（毫秒） |
| `gotun_probe_status` | Gauge | `service`, `output` | 健康状态：`up=1` / `degraded=0.5` / `down=0` / `disabled=-1` |
| `gotun_probe_success_total` | Counter | `service`, `output` | 探测成功累计次数 |
| `gotun_probe_failure_total` | Counter | `service`, `output` | 探测失败累计次数 |
| `gotun_route_probe_results_total` | Counter | `route`, `service`, `result` | 按入口、隧道、结果统计完整链路探测次数 |
| `gotun_route_probe_duration_seconds` | Histogram | `route`, `service` | 完整链路成功下载耗时（秒），包含正常和慢两类结果 |
| `gotun_conn_bytes_uplink_total` | Counter | `name`, `io` | 上行累计字节数（连接写出方向） |
| `gotun_conn_bytes_downlink_total` | Counter | `name`, `io` | 下行累计字节数（连接读入方向） |
| `gotun_conn_bytes_common_total` | Counter | `name`, `io` | 不区分方向的通用字节计数（FRPC/FRPS 使用） |
| `gotun_stream_open_duration_seconds` | Histogram | `status` | 打开一条 mux stream 的耗时分布 |
| `gotun_output_pool_get_total` | Gauge | `idx` | 连接池各槽位成功取流次数 |

## 分组说明

### 1. 链路质量探测（probe）

数据来自帧头探测 runner，每次探测成功/失败时刷新。是 tunnel 列表 up/down 健康徽标背后的数据源。

- 标签 `service`：tunnel 名称；`output`：出口地址。
- `gotun_probe_status` 取值：
  - `1`：up（健康）
  - `0.5`：degraded（探测窗口中包含失败样本）
  - `0`：down（已开启帧头探测且已有样本，但当前不可用）
  - `-1`：disabled（未开启帧头探测，或已开启但尚无探测样本/刚启用未探测）

每个 tunnel 的健康跟踪器创建时即写入一次 `gotun_probe_status` 初值，因此未探测/未开帧头的 tunnel 也会在指标中可见。刚启用、首次探测尚未完成的 tunnel 处于"未探测"中间态，记为 `-1`，待首次探测写入样本后再按真实状态刷新，避免误报为 down。

### 2. 完整链路探测（route_probe）

`route` 为智能路由入口名称，`service` 为成员隧道名称。同一隧道可在多个入口下独立出现。`result` 取值为 `normal`（正常）、`slow`（慢）、`failed`（失败）和 `common_failure`（多个可用成员在同一轮全部失败）。共同失败应结合帧探测和其他成员对照，也可能来自共用探测目标。

指标只计入实际执行并提交的探测，停用或未运行的成员不会增加失败计数。时延直方图记录成功下载耗时。重启 gotun 或重建入口会重置入口累计值，查询时使用 `rate()` 或 `increase()`。

### 3. 隧道流量字节计数（conn）

由 `StatsConn` / `StatsPacketConn` 包装 TCP/UDP 连接，在 Read/Write 时累加。

- 标签 `name`：tunnel 名/UUID；`io`：input/output 地址。
- 普通 Server 用 uplink/downlink 成对计数；FRPC/FRPS 用 common 计数（暂未严格区分方向）。

### 4. 多路复用流打开性能（stream / output）

- `gotun_stream_open_duration_seconds`：打开 mux stream 的耗时分布，bucket 为
  `0.01, 0.05, 0.2, 0.5, 2, 4, 10`（秒）。标签 `status` 区分取流路径：
  - `openStream`：命中已有连接
  - `makeStream`：新建连接
  - `waitMaker`：等待建连完成
  - `returnError`：取流失败
  - 以及 `probe_*`、`bandwidth_*` 前缀的探测、带宽测试取流路径。
- `gotun_output_pool_get_total`：按连接池槽位 `idx` 统计成功取流次数，用于观察多条底层连接的负载均衡情况。

## Grafana 隧道质量仪表盘

在 `app.yaml` 配置 `metrics_listen`，重启 gotun 后让 Prometheus 抓取 `/metrics`。以下示例适用于 Prometheus 与 gotun 运行在同一主机且能访问同一个回环地址。跨主机抓取时，将监听地址和目标改为 Prometheus 可访问的 gotun 内网地址。

```yaml
scrape_configs:
  - job_name: gotun
    scrape_interval: 15s
    static_configs:
      - targets: ["127.0.0.1:6060"]
```

在 Grafana 中导入仪表盘并选择对应的 Prometheus 数据源。通过「实例」「隧道」和右上角时间范围定位问题。顶部时间线用橙色显示帧探测不稳定，用红色显示不可用。下方可查看帧探测失败占比、平均 RTT，以及各入口的完整链路慢、失败、共同失败占比和成功下载 P95。完整链路默认按 5 分钟统计，可根据入口的探测间隔切换到更长的窗口。[gotun 隧道网络质量仪表盘](grafana-tunnel-quality.json)

Grafana 可查询的历史从 Prometheus 开始抓取时算起，由 Prometheus 保留策略决定。后台的 SQLite 历史可用于核对具体秒数、错误和连通确认。[逐次探测历史](probe-history.md)

## 常用 PromQL 示例

```promql
# 各隧道实时上行/下行带宽（字节/秒）
rate(gotun_conn_bytes_uplink_total[1m])
rate(gotun_conn_bytes_downlink_total[1m])

# 隧道健康状态（1=up, 0.5=degraded, 0=down, -1=disabled）
gotun_probe_status

# 隧道中断告警：状态为 down
gotun_probe_status == 0

# 帧探测失败比例超过 10% 的隧道
gotun_probe_loss_ratio > 0.1

# 各入口、隧道在过去 5 分钟内的慢、失败和共同失败次数
increase(gotun_route_probe_results_total{result=~"slow|failed|common_failure"}[5m])

# 取流耗时 P99（按路径区分）
histogram_quantile(0.99, sum by (status, le) (rate(gotun_stream_open_duration_seconds_bucket[5m])))
```
