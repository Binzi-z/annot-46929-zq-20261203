# 书桌选配服务（desk-configurator）

家具门店选配台的后端 Go 服务：顾客选定桌板 / 桌腿 / 抽屉等组后，服务立即判定
**哪些余下选项仍能参与一套满足全部兼容约束的完整搭配**；支持目录版本管理、
会话选择保存、商家批量修改兼容表 / 停售选项，以及按独立组件的内容寻址缓存。

- 仅使用 Go 标准库（`net/http`、`encoding/json`、`crypto/sha256` 等），**无第三方依赖、无需联网**；
  本机 Go 1.22+（开发机为 go1.27.4）即可构建运行。
- 所有目录与选配例子均为合成数据；`task/sample.json` 是任务附带的合成三组闭环样例，
  被测试直接读取用于验收。

## 核心语义

- 目录由若干**组（Group）**组成，每组恰好选一个**值（Option）**；组间约束是带方向的
  **允许对表（Edge.AllowedPairs）**。组-边图的连通分量即互无关联的**组件**
  （链、树、含小规模闭环的图都支持）。
- 一个选项 `v`（组 `g`）列为 `available=true`，当且仅当存在一套完整赋值：
  每个组取一个在售值、每条边的允许对都满足、所有已选值固定、且 `g=v`。
  判定由**完整回溯求解器**（前向检查 + 确定性字典序最优 witness）逐值强制求解得到，
  并由一个**独立穷举预言机**（笛卡尔积 + 叶节点全边校验）在测试与报告中交叉核对。
- 闭环陷阱：三组二元“不同值”三角形（`task/sample.json`）每条边的允许对都非空
  （每条边单独有解），但三角不等式在二元域上无全局解。服务对该目录给出
  `selection_infeasible` 且所有环内选项 `available=false`。

## 三种必须区分的结果

| 情况 | 表达 |
|---|---|
| 当前选择已无解（含已选选项停售、闭环全局矛盾） | HTTP 200，`status="selection_infeasible"` + `reasons[]`；逐选项 `available` 全为 false 的相关组 |
| 单个选项不可用（整体仍可交付） | HTTP 200，`status="ok"`，该选项 `active=false` 或 `available=false` |
| 目录版本已变化 | 带 `known_version` 查询且落后于当前版本 → HTTP **409** `status="version_changed"`、`current_version` |

另外，查询可显式携带 `catalog_version=N` **钉住历史不可变快照**，用于“修改目录时
旧版本查询同时到达”的场景；每次可行查询都返回确定性的 `witness`（按组 ID/值 ID
规范序的字典序最小合法搭配）供复核。

## 目录批量修改的原子性

`POST /api/v1/catalog/batch` 先在写锁内对整批做结构/引用校验（边存在、允许对的
值存在且属于边的端点组、选项存在、op 合法、非空），**全部通过后才 clone 当前版本、
打补丁、发布新版本**。任一输入无效返回 400 `code="invalid_batch"` 与逐条 `details`，
当前版本与历史快照完全不变。`base_version` 非零时做乐观并发检查，过期返回 409
`code="version_conflict"`。注意：**逻辑上无解但格式正确的兼容表不是批量错误**——
可解性在查询期由 CSP 层判定。

## 组件级缓存与局部失效

- 每个不可变目录版本按连通分量拆分；组件缓存键 =
  `SHA256(组件内容指纹: 组/选项/在售标记/每条边的完整允许对表) + 本地已选签名`。
- 修改一个组件的兼容表或停售其选项，只会改变该组件的指纹 → 该组件缓存未命中并重算；
  其他组件指纹不变、键不变 → 缓存命中，结果与之前逐字节一致。
- 缓存值是不可变的 `Availability`；缓存并发安全（mutex + 结果构造完成后才发布）。
- 每次查询返回 `stats`：组件总数/评估数、命中/未命中数、实际重算组件、
  本次新鲜约束边判定数、命中复用的约束边判定数、逐组件明细。

## 包布局

```
cmd/server/          HTTP 服务入口（-addr/-catalog demo|cycle|large/-large-n）
cmd/report/          大夹具局部修改缓存报告入口（-components 800 -seed 4242）
internal/catalog/   领域模型、版本化 Store、原子批量校验、合成夹具（demo/sample/大夹具）
internal/csp/       连通分量分解、内容指纹、确定性回溯求解器、逐值可用性、
                    独立穷举 Oracle、搭配校验器
internal/cache/     内容寻址的组件结果缓存（命中/未命中计数）
internal/service/   应用编排：会话、选择合并校验、逐组件缓存求解、结果/原因/统计、
                    net/http JSON 处理器
internal/report/    大夹具场景与报告生成（供 cmd/report 与测试共用）
internal/catalog/store_test.go, internal/csp/solve_test.go,
internal/service/acceptance_test.go, internal/service/http_test.go,
internal/report/report_test.go
task/sample.json    任务附带的三组闭环合成样例（被测试读取）
```

## HTTP API

所有响应为 JSON。示例默认服务地址 `http://127.0.0.1:18080`。

```bash
# 健康检查 / 目录（当前或历史版本）
curl -s http://127.0.0.1:18080/healthz
curl -s http://127.0.0.1:18080/api/v1/catalog
curl -s 'http://127.0.0.1:18080/api/v1/catalog?version=1'

# 商家批量变更：替换兼容表 / 停售选项（可在一个批次里放多条）
curl -s -X POST http://127.0.0.1:18080/api/v1/catalog/batch \
  -H 'Content-Type: application/json' -d '{
    "base_version": 1,
    "changes": [
      {"op":"set_compatibility","edge_id":"edge-top-legs",
       "allowed_pairs":[{"a":"top-oak","b":"legs-wood"},{"a":"top-walnut","b":"legs-metal"}]},
      {"op":"discontinue_options","option_ids":["top-oak"]}
    ]}'

# 保存顾客当前选择（每组至多一个值；允许保存之后被停售的值）
curl -s -X PUT http://127.0.0.1:18080/api/v1/sessions/cust-001/selection \
  -H 'Content-Type: application/json' \
  -d '{"selection":{"top":"top-oak","legs":"legs-wood","drawer":"drawer-2"}}'

# 查询可用性（按会话；也可直接内联 selection / component_id 范围）
curl -s -X POST http://127.0.0.1:18080/api/v1/query \
  -H 'Content-Type: application/json' -d '{"session_id":"cust-001"}'

# 客户端基于旧版本渲染 -> 409 version_changed
curl -s -i -X POST http://127.0.0.1:18080/api/v1/query \
  -H 'Content-Type: application/json' -d '{"known_version":1}'

# 钉住旧版本做历史查询（修改进行中的旧查询）
curl -s -X POST http://127.0.0.1:18080/api/v1/query \
  -H 'Content-Type: application/json' -d '{"catalog_version":1}'

# GET 便捷形式与缓存计数
curl -s 'http://127.0.0.1:18080/api/v1/availability?session_id=cust-001'
curl -s http://127.0.0.1:18080/api/v1/cache/stats
```

`POST /api/v1/query` 响应关键字段：

```json
{
  "status": "ok",                 // ok | selection_infeasible | version_changed(409)
  "catalog_version": 2,
  "current_version": 2,
  "groups": [{"id":"top","name":"经典桌板","selected":"top-oak",
              "options":[{"id":"top-oak","name":"橡木桌板","active":true,"available":true}]}],
  "witness": {"top":"top-oak","legs":"legs-wood","drawer":"drawer-2"},
  "reasons": [{"code":"selected_option_discontinued","group":"top","value":"top-oak", "...":"..."}],
  "stats": {"components_total":4,"cache_hits":3,"cache_misses":1,
            "recomputed_components":["..."], "per_component":[...]}
}
```

## 运行与验收

```powershell
# 全部单元/验收测试（含独立穷举对照、250 组随机目录、并发旧版本场景）
go test ./... -count=1

# 只看验收三大场景
go test ./internal/service/ -run 'TestAcceptance' -v

# 大夹具报告：800 个独立门店套装，局部修改一个闭环组件
go run ./cmd/report -components 800 -seed 4242

# 启动 HTTP 服务（默认合成 demo 目录：链 + 树 + 可解闭环 + 孤立组）
go run ./cmd/server -addr 127.0.0.1:18080 -catalog demo
# 其它初始目录：-catalog cycle（task/sample.json 式矛盾三角）/ -catalog large -large-n 500
```

测试与需求的对应：

| 验收点 | 测试 |
|---|---|
| 三组闭环无全局解（独立穷举覆盖） | `internal/csp/solve_test.go::TestTaskSampleTriangleNoGlobalSolution`（直接读取 `task/sample.json`）、`internal/service/acceptance_test.go::TestAcceptance1_ThreeGroupCycleNoGlobalSolution` |
| 已有选项停售 | `TestAcceptance2_SelectedOptionDiscontinued`（保存合法选择 → 批量停售所选桌板 → `selection_infeasible` + `selected_option_discontinued`；无效/过期批次不改变版本） |
| 修改目录时旧版本查询同时到达 | `TestAcceptance3_OldVersionQueriesDuringUpdate`（8 读 goroutine × 60 次钉 v1/known-v1 查询，与 12 次批量更新并发；钉 v1 结果始终等于 v1 穷举快照） |
| 局部修改后增量 == 清缓存全量，其他组件缓存有效 | `TestCacheIncrementalEqualsColdFullSolve`、`internal/report/report_test.go::TestLargeFixtureReport`、`cmd/report` |
| 求解器与穷举预言机一致性 | `TestRandomCatalogsAgainstOracle`（250 个随机小目录 × 多组件 × 空/随机已选）、`TestDemoCatalogSolverMatchesOracle` |
| HTTP 三种区分与批量原子性 | `internal/service/http_test.go`（进程内 `httptest.Recorder` 驱动真实 handler）、`internal/catalog/store_test.go` |

## 大夹具报告（本机实测摘录，`go run ./cmd/report -components 800`）

夹具：800 个互无关联的合成门店套装组件（链/树/可解三角/四组链各占 1/4），
共 2600 个组、2000 条兼容边；每个组件的表都含其规范合法搭配，随机额外对制造真实的
可选值分布。对 `set-0042`（cycle3 闭环组件）的第一条边做一次合法整表替换（仍含
规范搭配）：

```
合成大夹具: 800 个组件 | 2600 个组 | 2000 条兼容约束边
被修改组件: set-0042 (kind=cycle3)  改动边: edge-set-0042-top-legs
目录版本: v1 -> v2

首次全量查询(冷缓存): 581 ms
局部修改后查询(增量):  375 ms
清缓存全量求解(对照): 584 ms

查询覆盖组件数: 800；缓存命中: 799；缓存未命中(实际重算): 1
实际重算组件: [set-0042]
重算组件明细: id=set-0042 组=3 兼容边=3 求解调用=13 约束边判定=197 次
本次重算实际执行的约束边判定总数: 197
命中缓存复用的约束边判定(未重复求解): 140438

其他 799 个组件可选值缓存与修改前完全一致: true
增量结果 == 清缓存全量求解(可用性+确定性搭配+状态): true
独立穷举预言机核对全部 800 个组件(枚举完整搭配 89854 套): true
返回的确定性合法搭配通过全边校验: true
结论: PASS
```

## 环境备注

- 本交付物在一个隔离工作机中开发：该环境的操作系统策略禁止任何 TCP 监听
  （原始 `TcpListener` 绑定 loopback 也返回 WSAEACCES，且无端口排除段），
  因此未能在该机实跑监听端口的服务器冒烟；HTTP 契约由 `httptest.NewRecorder`
  对 `cmd/server` 使用的同一个 `service.NewHandler` 做全路由/状态码/JSON 测试覆盖，
  服务器二进制可正常构建并启动到 `ListenAndServe`。在普通本机环境
  `go run ./cmd/server` 即可监听。
- 该机无 C 编译器且 `CGO_ENABLED=0`，故 `go test -race` 不可用；并发安全通过
   mutex + 不可变快照 + 25 次重复运行并发测试（`-count=25`）验证。
