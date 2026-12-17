# HTTP API 参考

观澜的全部接口都是 `/api/*` 下的 JSON。除 `/api/healthz` 外全部需要鉴权；
写操作还要求防跨站请求头。两条通道的鉴权矩阵见 [DEVELOPMENT.md](../DEVELOPMENT.md) §3。

- **fnOS 统一网关通道**（应用中心打开）：管理员由网关注入 `X-Trim-Isadmin: true`；
  普通用户一律 403。
- **TCP 直连通道**（`http://NAS-IP:9780`）：只放行 GET；在设置页启用「远程访问登录」
  后需 HTTP Basic 凭据，同一来源连续失败 5 次暂停 60 秒。
- **写操作**（POST/PUT）额外要求请求头 `X-Requested-With: guanlan`，否则 403（防跨站）。

错误统一为非 200 + `{"error":"<code>"}`，例如 `{"error":"admin_only"}`。

## 通用

| 端点 | 方法 | 鉴权 | 说明 |
|---|---|---|---|
| `/api/healthz` | GET | 无 | 存活探针，恒返回 `ok` |
| `/api/realtime` | GET | 读 | 最新一个采集样本 |
| `/api/ring?sec=N` | GET | 读 | 内存环形缓冲快照（N ≤ 900，>900 按钳制处理） |
| `/api/series` | GET | 读 | 历史时序查询（见下） |
| `/api/meta` | GET | 读 | 版本 / 网卡 / 磁盘 / 传感器清单 / 内外网 IP / 存储与磁盘守卫状态 |
| `/api/processes` | GET | 读 | 进程列表（只读快照） |
| `/api/alerts` | GET | 读 | 未读数 + 活跃告警 + 近期历史 + 当前规则 |
| `/api/config` | GET | 管理 | 当前配置（采集间隔、保留天数、登录开关、磁盘阈值） |
| `/api/config` | POST | 管理 + CSRF | 修改配置（见下） |
| `/api/config/export` | GET | 管理 | 导出配置 JSON |
| `/api/config/import` | POST | 管理 + CSRF | 导入配置 JSON |
| `/api/net` | GET | 读 | 局域网直连状态（`tcpEnabled` / `tcpPort` / `restartRequired`） |
| `/api/net` | POST | 管理 + CSRF | 切换局域网直连（见下），重启应用后生效 |
| `/api/data/clear` | POST | 管理 + CSRF | 清空历史数据：body `{"confirm":"CLEAR"}` 清空全部；可加可选 `"before":<Unix 秒>` 只删除早于该时刻的时序与告警（见下） |
| `/api/alerts/rules` | POST/PUT | 管理 + CSRF | 整体替换告警规则（≤32 条） |
| `/api/alerts/ack` | POST | 管理 + CSRF | 确认告警 |
| `/api/visitors?hours=24` | GET | 读 | 按来源 IP 汇总的访问记录（`hours` 1~720；可选 `ip` 子串、`fail=1`、`limit`） |
| `/api/history/export` | POST | 管理 + CSRF | 创建历史导出任务（见下），body 可带 `start`/`end`（Unix 秒，缺省全量） |
| `/api/history/export/status` | GET | 管理 | 查询导出任务进度（`?id=`） |
| `/api/history/export/download` | GET | 管理 | 下载已完成的导出文件（`?id=`；不压缩、带 `Content-Length`） |
| `/api/history/import` | POST | 管理 + CSRF | 导入历史库（`?dryRun=1` 只预览，见下） |

## 清空历史 `POST /api/data/clear`

- body 必须带 `"confirm":"CLEAR"`（否则 400 `confirm_required`），仅管理员 +
  `X-Requested-With: guanlan`。
- `"before"` 缺省或为 `0`：清空全部历史时序（`points_l0/l1/l2`）与告警记录
  （`alerts`），降采样游标 `ds_l1_pos/ds_l2_pos` 归零。
- `"before":<Unix 秒>`：只删除 `t < before` 的时序与 `started < before` 的告警，
  **保留该时刻及之后的数据**；降采样游标保持不变。`before` 为负数或晚于当前
  时间返回 400 `bad_before`，不删除任何数据。
- 配置、`access_hourly`、`metrics`、`meta` 不受影响；删除后执行 `VACUUM` 回收空间。
- 响应：`{"cleared":true}`；带 `before` 时额外返回 `"before":<值>`；失败返回 500
  `clear_failed`。

## 序列查询 `GET /api/series`

| 参数 | 说明 |
|---|---|
| `metrics` | 逗号分隔的序列名（≤24 个），见下表 |
| `start` / `end` | Unix 秒，`start < end`，否则 400 |
| `level` | `l0`（原始，默认保留 30 天）/ `l1`（5 分钟聚合，180 天）/ `l2`（1 小时聚合，365 天） |

响应：

```json
{
  "start": 1792974304, "end": 1792981306, "level": "l0",
  "series": {
    "cpu":        [[1792974304, 12.5], [1792974314, 9.1]],
    "temp.sda":   [[1792974304, 38.0], [1792974314, 38.0]]
  }
}
```

时间值为 Unix 秒，数组第二位为数值（百分比 0-100、°C、B/s、RPM、W）。

## 序列命名

| 前缀 / 名称 | 含义 |
|---|---|
| `cpu`、`mem_pct`、`swap_pct` | CPU 总占用、内存、Swap 占用（%） |
| `gpu_pct`、`npu_pct` | GPU/NPU 活动代理（实时频率÷最高频率，非官方利用率） |
| `load1` / `load5` / `load15` | 系统负载 |
| `power_w` | 整机功率**估算**（无功率计，模型推算，约 ±30%） |
| `fan` | 风扇转速（RPM） |
| `temp.<zone\|盘名>` | 温度（°C）：thermal zone 或磁盘 |
| `net.<iface>.rx` / `.tx` | 网卡速率（B/s） |
| `disk.<dev>.r` / `.w` | 磁盘读写速率（B/s） |
| `uptime` | 运行时长 |

## `POST /api/config`

body 为部分更新（只传要改的字段）：

```json
{
  "intervalMs": 2000,
  "dbIntervalMs": 10000,
  "retainDays": { "l0": 30, "l1": 180, "l2": 365 },
  "authEnabled": true,
  "authUser": "admin",
  "authPass": "at-least-4-chars",
  "diskMinGb": 5
}
```

约束：`intervalMs` 100~15000；`dbIntervalMs` 只接受 5000/10000/15000/30000/60000；
保留天数 1~3650 且 `l0 ≥ 1`；`authPass` 4~128 字符（启用登录时必填，密码不回显）；
`diskMinGb` 0~100000（0 = 关闭保护）。响应回显修改后的完整配置。

## `POST /api/net`

body：`{"tcpEnabled": true|false}`。要求 `X-Requested-With: guanlan`（CSRF），
非管理员 403；写入 `meta.tcp_enabled` 后返回
`{"tcpEnabled": bool, "tcpPort": 9780, "restartRequired": true}`。
**修改需重启应用生效**（应用设置页保存后有提示；`GUANLAN_DISABLE_TCP=1/true/yes/on`
可强制关闭直连，优先级高于该开关）。

## 历史导出

导出是**后台异步任务**：先创建任务拿 `id`，轮询进度，完成后用浏览器原生下载
（设置页已封装好这三步）。任务只允许一个并发，同一时间重复创建返回 409。

### `POST /api/history/export`

```json
{ "start": 1792974304, "end": 1792981306 }
```

- `start`/`end` 为 Unix 秒，均可省略；省略或 `end` 晚于当前时间时按当前时间，
  `start < 0` 按 0，`start > 0 且 start >= end` 返回 `400 {"error":"bad_range"}`。
- 有任务正在生成时返回 `409 {"error":"busy"}`。
- 成功返回 `{"id":"<12字节hex>","start":<实际开始>,"end":<实际结束>}`。

导出内容：`metrics` / `meta` 全量，`points_l0/l1/l2`、`access_hourly`、`alerts`
按时间段裁剪；导出库与主库表结构一致，可直接被 `/api/history/import` 识别。
限制：单次最多 4000 万行、2GB；任务 30 分钟后自动过期清理。

### `GET /api/history/export/status?id=<id>`

```json
{
  "id": "a701be4863d9fab09aa6d5d9",
  "status": "running",        // running | done | error
  "stage": "copy",            // count | metrics | <指标名> | access | alerts | done
  "done": 8541, "total": 232600, "bytes": 200704,
  "start": 1792974304, "end": 1792981306,
  "error": ""
}
```

未知 `id` 返回 404；`error` 非空时前端应提示失败原因（如
`too_large: <n> rows (limit 40000000)`、`too_large: <n> bytes`、`export_empty`）。

### `GET /api/history/export/download?id=<id>`

仅在 `status == "done"` 时可用，否则 `409 {"error":"not_ready"}`。
响应为 `application/octet-stream`，带 `Content-Disposition: attachment` 与
`Content-Length`，**不经过 gzip**（浏览器下载栏可显示真实进度）。
下载结束（或任务过期）后临时文件与任务记录自动清理；断点续传不支持，中断后
需重新生成。

## 历史导入

`POST /api/history/import`，body 为之前导出的 `.db` 文件字节（上限 1GB）。

- `?dryRun=1`：只校验并统计，返回
  `{"ok":true,"l0":1633724,"l1":82123,"l2":5904,"total":1721751}`，
  设置页用它在正式导入前给用户预览。
- 校验：必须含 `metrics/points_l0/l1/l2` 四张表（否则 400
  `not_guanlan_backup`）；文件中的序列名必须都是当前库认识的（否则 422
  `metrics_mismatch`；当前库多出的新指标不影响旧备份导入）。
- 非 dryRun：按主键 `INSERT OR REPLACE` 合并三层时序（幂等、覆盖同时间点），
  不改动当前配置；返回 `{"imported":true,"totalRows":<合并后总行数>}`。
  合并后降采样游标归零，按保留窗口重新聚合。



- `/api/healthz` 固定免认证（供网关/监控探活），只返回 `ok`，不泄漏任何信息。
- 密码只以加盐迭代摘要存于本地 SQLite，接口任何响应都不含明文或摘要。
- TCP 通道入口会剥掉全部 `X-Trim-*` 请求头，伪造管理员身份无效（有单测覆盖）。
