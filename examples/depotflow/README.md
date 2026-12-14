# DepotFlow 多仓调拨与盘点服务

这是一次本机多会话协作验收的独立 Go 示例，使用仓库现有的 SQLite 驱动和标准库。只监听回环地址，不存放用户数据。各文件使用 package main。所有写操作必须是一次原子事务，失败不记流水，崩溃重开不能丢掉先前提交的业务和请求去重记录。

## 本地复验

在仓库根目录用 PowerShell 执行。Go 负责构建服务和包内测试，两个外部客户端只依赖 Python 3 标准库。每个套件使用自己的临时数据库及回环随机端口。并发套件会终止自己启动的测试服务并重开同一个数据库。下面的命令可重复检查业务结果，不启动任何 AI 会话，也不会代替原生客户端协作验收。

```powershell
go test ./examples/depotflow -count=1 -v
go build -o bin/depotflow.exe ./examples/depotflow
$app = (Resolve-Path ./bin/depotflow.exe).Path
python -X utf8 -B examples/depotflow/functional.py $app
python -X utf8 -B examples/depotflow/race.py $app
```

## 业务契约 v1

程序启动参数为 --addr 127.0.0.1:0 --db <临时数据库路径>。标准输出首行写实际 http://127.0.0.1:端口。返回 JSON，成功 200。错误响应含非空字符串 error。非法参数或多余字段/多段正文 400，资源不存在 404，不支持的方法 405，库存不足、重复业务号、状态冲突、幂等冲突 409。所有标识（key、id、src、dst、sku）限 ASCII 字母数字、下划线、连字符，1 到 48 字符。qty 为 1..1000000 的整数。以下清单列出全部允许的 JSON 字段，均必填。路径不带 body 的 GET 无参数。

| 接口 | JSON 请求 | 响应或业务语义 |
|---|---|---|
| GET /health | | {"ok":true} |
| POST /receipts | key,src,sku,qty | 给 src 入库，返回该仓库存 |
| POST /transfers | key,id,src,dst,sku,qty | src 与 dst 必须不同；冻结 src 可用量，返回状态 reserved 的单据 |
| POST /transfers/{id}/dispatch | key | 仅 reserved 可发运，源仓 on_hand 和 reserved 同减，状态 transit |
| POST /transfers/{id}/receive | key | 仅 transit 可签收，目标仓 on_hand 增加，状态 received |
| POST /transfers/{id}/cancel | key | 仅 reserved 可取消，释放冻结，状态 cancelled |
| GET /stock/{src}/{sku} | | 库存字段 src,sku,on_hand,reserved,available；从未入库的组合为 404 |
| GET /transfers/{id} | | 单据字段 id,src,dst,sku,qty,state |
| GET /events | | {"count":总成功变更数,"events":[...]} 最近 100 条，按 seq 递增，字段 seq,key,kind,id,src,dst,sku,qty；入库 id 与 dst 为空串 |
| GET /summary/{sku} | | 汇总字段 sku,on_hand,reserved,available,in_transit,total,warehouses。仓库列表为库存对象，按 src 递增，total = on_hand + in_transit；从未入库 SKU 为 404 |

写请求全局使用 key 保证幂等。同一语义重放必须返回首次成功时的 JSON，即使库存或单据之后已改变。不同语义复用成功 key 需 409。失败请求不占用 key。并发不能超卖或重复扣减。仓库 on_hand=available+reserved，所有仓与在途之和等于累计入库。

## 分工和内部接口

- @api 负责 main.go 和 main_test.go。解析路由、严格输入校验、错误响应。定义 type Command struct { Kind, Key, ID, Src, Dst, SKU string; Qty int } 供全包使用，读请求 Kind 为 stock、transfer、events、summary。写请求 Kind 为 receipt、reserve、dispatch、receive、cancel。字段不适用时用零值。调用 openLedger(path string) (*ledger,error)、(*ledger).Close() error、(*ledger).run(c Command) (any,int,error)。所有函数返回顺序为响应、HTTP 状态、错误；成功 error 为 nil，HTTP 层统一生成错误 JSON。
- @ledger 负责 ledger.go 和 ledger_test.go。打开和初始化 SQLite、连接串行化、事务、去重、重放、写流水、stock/transfer 查询。实现上述 ledger 方法。表 stock(src TEXT,sku TEXT,on_hand INTEGER,reserved INTEGER) 主键(src,sku)；transfers(id TEXT PRIMARY KEY,src TEXT,dst TEXT,sku TEXT,qty INTEGER,state TEXT)；events(seq INTEGER PRIMARY KEY AUTOINCREMENT,key TEXT UNIQUE,kind TEXT,id TEXT,src TEXT,dst TEXT,sku TEXT,qty INTEGER)，业务列均非空。另建去重表。写操作在事务中调用 applyChange，成功后写一条完整流水（用它返回的补全命令 filled）和去重响应。读取汇总调用 reportView。SQLite 单一连接，传入事务始终非空。返回 JSON 由 HTTP 层编码，测试按编码后字段核对。
- @domain 负责 domain.go 和 domain_test.go。实现 func applyChange(tx *sql.Tx,c Command) (response any,filled Command,status int,err error)；只写 stock 和 transfers 两表。状态操作取单据补全 filled 的 Src,Dst,SKU,Qty 等字段，保留新 Key 和 Kind。单测可在测试事务自建上述两表。
- @report 负责 report.go 和 report_test.go。实现 func reportView(tx *sql.Tx,c Command) (any,int,error)，处理 events 与 summary。只读上述三表。单测独立建表或调用 ledger。
- @spec、@race 独立交付 Python 标准库黑盒功能与并发恢复验收；@review 负责独立审查与集成回归。各 Go 参与者的非接口辅助类型和函数名请自行加模块前缀，避免冲突。只编辑自己分工的文件。源码齐备前可先保存然后稍后联调，不要创建占位实现。

## 联调变更 DF-02

仓库人员需要按某个 SKU 追查调拨历史。增加 GET /events/{sku}，保留原 GET /events 的行为。HTTP 层仍使用 Kind 为 events 的 Command，SKU 非空时执行筛选。标识校验遵循 v1。无记录返回 200 与 {"count":0,"events":[]}。count 为该 SKU 全部记录数，先按 SKU 过滤再取最近 100 条，按全局 seq 递增。不得重新编号或混入其他 SKU。覆盖两个 SKU 交错写入、超过 100 条、无记录和旧客户端回归。

## 联调确认 DF-04

同一 JSON 对象内的重复字段使请求语义不明确，返回 400，不能改库存、占用 key 或产生流水。GET 均无查询参数，传入非空查询串时返回 400。key 仅用于写入去重，正常读取不需要它。启动参数 --addr 仅接受回环 IP。
