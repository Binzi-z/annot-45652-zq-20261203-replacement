# 卸货平台扫描复查服务（Go 标准库，Windows 本机运行）

## 解决的问题

- 两台扫码枪重复上报 → 同回执号同内容按**重发幂等**处理，绝不重复计数
- 同回执改内容 → 拒绝（409），必须提交一条 `rechecks` 引用原回执的**复检记录**
- 复检可多次分叉 → 分叉未裁决区域标为 `pending_review`
- 裁决带显式 `seen` 列表 → **只覆盖当时已看到的分支**；迟到的相异分支自动让受影响件重新待复查
- 审核员要解释单件结论 → 单件证据查询给出参与回执、完整复检链、裁决链与可读理由
- 件号上限 **1 万亿（10^12）** → 全程只操作区间端点（扫描线 + 懒删除堆），不开大数组
- 证据结果只取决于记录集合 → 评估是纯函数，**与 HTTP 消息到达顺序无关**（有专门测试）

## 运行

```powershell
go run .                 # 默认监听 127.0.0.1:8080
$env:ADDR="127.0.0.1:9090"; go run .
```

## API

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/batches` | 建批，体 `{"id":"b","range":[lo,hi]}` |
| GET  | `/batches` | 批次列表 |
| POST | `/batches/{id}/scans` | 扫描/复检（见下） |
| POST | `/batches/{id}/decisions` | 复查裁决 |
| GET  | `/batches/{id}/summary` | 最大连续段 + 精确总数，支持 `?window=lo-hi` |
| GET  | `/batches/{id}/items/{item}` | 单件证据（回执链 + 裁决链 + 理由） |

扫描报文（字段与 `task/sample.json` 完全一致，`range` 同时接受 `[lo,hi]` 和 `{"lo":..,"hi":..}`）：

```json
{ "id": "B2", "device": "B", "range": [114, 117], "type": "damage", "rechecks": "B1" }
```

裁决报文（`seen` = 裁决时已经看到的分支回执；`type` 为裁决结论）：

```json
{ "id": "J1", "range": [112, 114], "type": "damage", "seen": ["A2", "B2"] }
```

状态四值：`released` / `rejected` / `pending_review` / `uncovered`（批次内无扫描覆盖的空洞）。

## 判定规则（顺序无关）

对任一件号 x：

1. 无任何覆盖回执 → `uncovered`
2. 覆盖回执观察类型一致（重复上报只是多份同类型证据）→ 直接 `released` 或 `rejected`
3. 存在 clear/damage 分叉 → 取 id 字典序最靠前的**有效裁决**：
   - 有效 ⇔ 所有覆盖 x 且与裁决类型相异的回执都在该裁决 `seen` 中
   - 迟到的相异分支不在 `seen` → 裁决在该件自动失效 → 重新 `pending_review`
4. 无有效裁决 → `pending_review`

## 三个演示场景（测试中可直接看输出）

```powershell
go test -run "TestDemo" -v .
```

1. **相邻 vs 共享一个件号**（`TestDemoAdjacentVsShared`）：`[1,4]clear` 与 `[5,7]damage` 贴边但不相交，各自独立成段；`[8,9]clear` 与 `[9,10]damage` 共享件 9 → 件 9 单独成为 `pending_review` 段。
2. **裁决只盖部分区间 + 迟到分支**（`TestDemoPartialDecisionAndLateBranch`）：裁决 J1 只盖 `[3,6]`；之后到达的 R3 使 `[5,6]` 重新待复查，而 `[3,4]` 裁决保持有效。
3. **批次中部空洞**（`TestDemoHoleInMiddle`）：`111..119` 无任何回执 → `uncovered` 段，与两侧状态段清晰分离；窗口查询跨空洞时计数仍精确。

## 验证与压测

```powershell
go test -count=1 -v .
```

- `TestDifferentialSmallRange`：200 组随机小批次，扫描线引擎与**逐件暴力参考**对拍（逐件状态、段边界、精确总数、窗口裁剪）
- `TestOrderIndependence`：同一记录集合以 50×4 种乱序经 HTTP 入库，汇总与单件证据必须逐字节相同（`reflect.DeepEqual`）
- `TestStressSparseBatch`：**40,000 条稀疏回执 + 4,000 条裁决**，件号空间 0..10^12；整批段长度合计精确等于 10^12+1，300 个窄窗口与独立扫掠暴力实现逐段对拍，200 件抽样证据核对；引擎实测约 90ms
- `TestHTTPEndpoints`：端到端覆盖 201/202/400/404/409、重发计数、窗口查询
- `TestLoadSampleJSON`：直接解析交付物 `task/sample.json`

## 文件结构

| 文件 | 职责 |
|---|---|
| `types.go` | 类型、闭区间、JSON 兼容、状态常量 |
| `store.go` | 批次存储、幂等去重、复检/裁决校验、RWMutex 并发保护 |
| `engine.go` | 纯函数评估 `evaluateAt`、扫描线 `ComputeSummary`（端点事件 + 懒删除堆） |
| `evidence.go` | 单件证据、复检链回溯、裁决有效性与中文理由 |
| `server.go` / `main.go` | net/http 路由与启动 |
| `*_test.go` | 演示、暴力对拍、顺序无关、HTTP、压测 |
| `demo.ps1` | 本机端到端演示脚本 |
