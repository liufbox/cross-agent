# Stockflow 库存与订单协作验收

目标是在本机用一个能重启的库存服务，验证四个不同原生会话能共同交付程序。使用仓库已有的 Go 模块和 SQLite 驱动，不需要外部服务。示例只监听本机回环。

## 运行与接口

在仓库根目录可以一次复验全部交付。两个脚本分别启动独立进程和临时数据库，结束后自动清理。

```powershell
go test ./examples/stockflow -count=1
go build -o bin/stockflow.exe ./examples/stockflow
$stockflow = (Resolve-Path ./bin/stockflow.exe).Path
python -X utf8 -B examples/stockflow/functional.py $stockflow
python -X utf8 -B examples/stockflow/recovery.py $stockflow
```

在仓库根目录运行 `go build -o bin/stockflow.exe ./examples/stockflow`。在空的测试目录中运行 `stockflow.exe --addr 127.0.0.1:0 --db store.db`。首行标准输出必须是实际的 `http://127.0.0.1:端口`。服务一直运行到被停止。重启同一数据库要恢复库存、订单、流水及请求去重信息。

| 请求 | 输入及成功响应 |
| --- | --- |
| GET /health | `{"ok":true}` |
| POST /stock | `{"key":"s1","sku":"A","qty":10}` 入库，返回该商品库存 |
| POST /orders | `{"key":"r1","id":"O1","sku":"A","qty":4}` 预占，返回订单 |
| POST /orders/O1/cancel | `{"key":"c1"}` 取消并释放预占，返回订单 |
| POST /orders/O1/ship | `{"key":"h1"}` 发货并扣减实物及预占，返回订单 |
| GET /stock/A | `{"sku":"A","on_hand":10,"reserved":4,"available":6}` |
| GET /orders/O1 | `{"id":"O1","sku":"A","qty":4,"state":"reserved"}`，终态为 `cancelled` 或 `shipped` |
| GET /events | `{"count":2,"events":[...]}`，按递增序号返回最近 100 条，count 为全部成功变更数。每项至少含 seq、key、kind、sku、qty，kind 从 stock、reserve、cancel、ship 中取值 |

成功状态均为 200，失败响应为非空 `error` 字符串的 JSON 对象。请求键、订单号和 SKU 使用 1 到 64 个 ASCII 字母、数字、下划线或连字符，数量为 1 至 1,000,000 的整数。缺字段、非法格式、未知输入字段、多段正文返回 400。未找到返回 404，错误 HTTP 方法返回 405。库存不足、重复订单号、对终态做新操作和同一 key 不同语义请求返回 409。未成功的操作不改变任何业务数据。重复提交相同 key 和相同语义返回第一次成功的响应，即便此后状态已变化。不重复加库存、不重复产生流水。并发预占不得超卖。

## 分工与交接

- Codex 的 `@api` 负责 `main.go`、`main_test.go`，实现 HTTP、校验、启动与集成测试。只使用本目录内的 Go package main。
- Codex 的 `@store` 负责 `store.go`、`store_test.go`，实现事务、幂等、状态机、流水、并发测试。经原生线程收到开工消息后开始。程序接口为 `openStore(path string) (*store,error)`、`(*store).Close() error`、`(*store).apply(kind,key,id,sku string,qty int) (any,int,error)`、`(*store).get(kind,id string) (any,int,error)`。apply 的 kind 使用上表事件类型。get 使用 stock、order、events。int 为 HTTP 状态码。未使用的参数传空字符串或 0。返回可 JSON 编码的结构。
- Claude Code 的 `@spec` 负责 Python 标准库黑盒功能验收，覆盖正常流程、错误输入、回放、库存守恒及流水。交付 `functional.py`。
- Claude Code 的 `@qa` 负责 Python 标准库并发与重启验收，覆盖并发抢占、同键并发、防超卖、进程中止后重开及去重。交付 `recovery.py`。

两个 Python 脚本均以唯一命令行参数接收待测程序绝对路径，自建临时目录并只停止自己启动的子进程，使用随机回环端口。失败退出非零，成功输出断言概况。先验证 10 件入库、4 件预占和取消，再验证发货。并发用例至少 20 个请求竞争 7 件库存，恰好 7 个成功。禁止修改真实数据库或用户配置。
