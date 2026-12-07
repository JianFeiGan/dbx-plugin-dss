# DSS 插件测试证据

日期：2026-11-30
版本：`0.1.0`（`io.github.jianfeigan.dss`）
环境：macOS darwin-arm64，Go toolchain 本机，DSS 测试环境 `http://dss-test.example.com:8085`，测试账号 `demo-test`

## 1. 静态检查与单元测试

| 命令 | 结果 |
| --- | --- |
| `gofmt -l internal` | 无输出 |
| `go vet ./...` | 通过 |
| `go test ./...` | `internal/dss`、`internal/rpc` 全部通过 |
| `node scripts/check-version.mjs` | `version check ok: 0.1.0` |

单元测试覆盖：

- 配置校验：缺失 / 相对 / 非 http(s) 地址、缺失用户名或密码；
- 登录、Cookie 复用、`data.userName` 提取；
- 401 + `status=-1` 会话失效后仅重登一次并重试；
- 工作空间、项目、数据库、表、表结构聚合、统计参数、分区、UDF；
- 搜索过滤（库名 / 表名、忽略大小写）与条数上限；
- 错误分类（auth / forbidden / not_found / api / network）；
- RPC 生命周期、MCP 白名单、未知工具与缺参拒绝、端点回退、凭证优先级、limit 钳制。

## 2. fake DSS MCP probe

命令：

```bash
python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dss
```

结果：`PROBE PASS`，29 项全部通过：

- `plugin/initialize`、`connection/test`、`connection/connect`、`dss/ping`；
- `mcp/tools` 返回 9 个工具，全部 `readOnlyHint=true` 且都声明 `connectionId`；
- Cookie 会话建立后复用；强制一次 401 后重登一次并恢复；
- `list_workspaces`、`list_projects`（显式 / 单工作空间自动选择）；
- `list_databases`、`list_tables`、`search_tables`（表名 / 库名过滤、limit 钳制）；
- `get_table_schema`（聚合 `getTableBaseInfo` + `getTableFieldsInfo`，正确发送 `tableName`）；
- `get_table_statistics`（`pageSize=99999` 钳到 1000、`pageNow=0` 归 1、`partitionSort` 默认 `desc`）；
- `list_partitions`、`list_udfs`；
- 未知工具、缺 `database`、错误密码均被拒绝；无效请求不会触达 `/datasource/tables`。

## 3. 真实测试环境 E2E（sidecar 直连）

方式：分别用 `backend/bin/dbx-plugin-dss` 与打包产物内的 `bin/darwin-arm64/dbx-plugin-dss` 启动 sidecar，按 JSON-RPC 依次调用 9 个 MCP 工具；账号密码仅通过进程环境变量传入，不写入任何文件。两种二进制结果一致。

| 工具 | 结果 |
| --- | --- |
| `connection/test` | PASS，登录成功，`workspaceCount=1` |
| `connection/connect` | PASS |
| `list_workspaces` | PASS，1 个工作空间：`DSS`（id 225，`workspaceType=project`） |
| `list_projects(workspaceId=225)` | PASS |
| `list_databases` | PASS，136 个数据库 |
| `list_tables(database=demo_db)` | PASS，1 张表 `demo_table` |
| `get_table_schema` | PASS，`fieldCount=27`，含 `creator=hive`、`partitionTable=false` |
| `get_table_statistics` | PASS，`fieldsNum=27`、`rowNum=0`、`fileNum=0`、`tableSize="0.0 B"` |
| `list_partitions` | PASS，返回 `{"partitionInfo":{"isPartition":false,"tableName":"demo_db.demo_table"}}` |
| `search_tables(keyword=demo)` | PASS，返回 50 条（达到默认 limit 50） |
| `list_udfs` | PASS，返回空 UDF 树（当前账号无可见 UDF） |

结论：元数据类 9 个只读工具在测试环境全部可用。

## 4. 打包

```bash
npx --yes @dbx-app/plugin-cli@0.1.9 package .
```

产物包含 `bin/darwin-arm64/dbx-plugin-dss`、`manifest.json`、`ui/index.html`、图标与 `checksums.json`。

- 包内 `manifest.json`：插件 ID `io.github.jianfeigan.dss`、版本 `0.1.0`、9 个工具；
- 包内非二进制文本文件无 `{{` 占位符；
- UI `<script>` 通过 `node --check` 语法检查；
- 包内二进制重跑 fake DSS probe：29 项全 PASS；
- 包内二进制重跑真实测试环境 E2E：9 个工具全 PASS。

- 大小：`5,506,553` 字节
- SHA256：`a6c468d2f0b4252b14d7a3f2d2eacf1e90ed3071b077a391e678d7cbe0b3cce4`
- 已安装到本机 DBX：`~/Library/Application Support/com.dbx.app/plugins/io.github.jianfeigan.dss/versions/0.1.0/`，activation sequence 1，安装后 5/5 checksums 校验通过。

## 5. 未覆盖 / 阻塞项

| 能力 | 状态 | 原因 |
| --- | --- | --- |
| 表数据查询 / 执行 SQL | 未实现 | Linkis `entrance/execute` 对测试账号报 `LabelCheckException 50079`；Scriptis 另有 HDFS 用户目录缺失（80003）；账号名含 `-` 与 `UserCreatorLabel` 解析冲突 |
| 数据血缘 / 开发流程 / 上下游 | 未实现 | 测试环境 `/dss/data/governance/asset/*` 返回 404（服务未部署）；生产环境该服务存在，但用户明确只使用测试账号 |
| DBX 工作台 UI | 未实机点击 | 插件文件已装入本机 DBX，但 DBX 进程启动早于安装；需重启 DBX 后在插件中心加载，才能实机打开工作台 |
| DBX 宿主端 MCP | 未验证 | 当前 dbx MCP server 启动早于插件安装；需重启 DBX 并 `/mcp` 重连后，9 个工具才会出现在宿主端 |

`list_partitions` 的真实响应结构为 `{"partitionInfo":{"isPartition":false,"tableName":"db.table"}}`，字段在 `partitionInfo` 下，不是顶层 `isPartitionTable`。

## 6. 安全边界

- 未使用、未存储任何生产凭证；只测试环境账号。
- 账号密码只在 sidecar 进程内存中使用；不写入 `spec`、代码、脚本、日志或打包产物。
- 所有 MCP 工具在 manifest 中声明 `access: read`，代码只调用 DSS 查询接口，无写操作。

## 7. 回归记录（2026-11-30）

本轮未改动插件源码与产物，`dist/` 未重新打包；对已装入 DBX 的 `0.1.0` 重跑全套检查：

| 检查 | 命令 / 方式 | 结果 |
| --- | --- | --- |
| 版本一致性 | `node scripts/check-version.mjs` | `version check ok: 0.1.0` |
| 格式 / 静态检查 | `gofmt -l internal .`、`go vet ./...` | 无输出 / 通过 |
| 单元测试 | `go test ./...` | `internal/dss`、`internal/rpc` 通过 |
| 重新构建 | `go build -trimpath -ldflags="-s -w" -o bin/dbx-plugin-dss .` | `BUILD_OK` |
| fake DSS probe（构建二进制） | `python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dss` | 29 项 PASS |
| 真实 E2E（构建二进制） | sidecar 直连测试环境 | 9 工具 PASS（工作空间 1、库 136、表结构 27 字段、搜索 50） |
| 产物完整性 | `.dbxp` SHA256 与 `artifact.json`、README 记录比对 | 一致：`a6c468d2…b3cce4`，5,506,553 字节 |
| 包内校验和 | `checksums.json` 5/5 重算 | 通过 |
| 包内 probe / E2E | 解包到临时目录后重跑 | 29 项 PASS；9 工具 PASS |
| 工作台 UI（mock 桥） | Chrome DevTools 注入 `window.dbxPlugin` mock 后逐页操作 | 8 次 `invoke` 全部带 `connectionId` 与正确参数；库下拉、表列表、表结构（字段/分区标记）、统计、分区、工作空间/项目、UDF 错误分支渲染正常，无 JS 报错；错误文案已剥离 `not_connected:` 前缀 |
| DBX 宿主端 | 本会话 `dbx` MCP 工具清单 | 9 个 DSS 工具尚未暴露：dbx MCP server 启动早于插件安装，需用户执行 `/mcp` 重连（若仍未出现则重启 DBX） |

未发现回归缺陷。

## 8. 生产环境能力调查（2026-11-30）

目的：核实三项未实现能力（表数据查询 / 数据开发流程 / 血缘）在生产环境（DSS 1.1.1）是否可落地。
方式：浏览器实机登录 + UI 点击操作 + 同源 fetch 取证 + sidecar 等价 HTTP 请求；凭证仅经进程环境变量传入，不落盘。
账号：生产 `demo-user`（工作空间 `dss`，id 225；非管理员，角色 analyser）。

### 8.1 元数据（已实现的 9 个工具）

生产环境全部可用：工作空间 1 个（id 225）、库 57+、`demo_db` 3 张表（`orders_active`、`orders_fees`、`demo_table`）；`getTableBaseInfo` / `getTableFieldsInfo` / 统计 / 分区 / 搜索 / UDF 均返回正常。

### 8.2 表数据查询 / 执行 SQL：被平台权限阻塞（UI 同样失败）

前端 bundle 中 `entrance/execute` 的真实请求体（浏览器 XHR 抓包，无 `labels` 字段，标签由网关服务端注入）：

```json
{"executeApplicationName":"hive","executionCode":"select * from demo_db.demo_table limit 100",
 "runType":"hql","params":{"variable":{},"configuration":{"special":{},"runtime":{"args":"","env":[]},"startup":{}}},
 "source":{"scriptPath":"demo_db.demo_table_select.hql"}}
```

探针结果（`/entrance/execute` + `/entrance/{execID}/status` + `/jobhistory/list`）：

| 环境 | 提交 | 终态与错误 |
| --- | --- | --- |
| 生产 | 200，返回 taskID/execID | Failed，`errCode=22004 用户demo-user在机器不存在，请确认是否申请了相关权限` |
| 生产（UI 点击「查询表 → 执行」） | 同左 | 同上，任务 297777 / 297778 / 297779 |
| 测试（UI 点击执行） | 同左 | Failed，`50079 UserCreatorLabel must be need`，任务 64995 / 64996 |

附加证据：

- 两个环境的 `/filesystem/getUserRootPath?pathType=hdfs` 均 400：`80003 User local root directory does not exist`；Scriptis 左侧 HDFS/工作空间树为空，结果文件路径不可读。
- 生产 32 页任务历史全部为 Failed/Cancelled，无一次成功执行；全部属于本账号。
- `dss/scriptis/backgroundservice`（后台/导入导出执行）同样走异步 jobhistory 查询，无同步取结果捷径。
- 客户端尝试补齐 `labels.userCreator`（含 `demo-user-IDE` 格式）在生产与测试均无改善：生产不依赖客户端标签（无标签也可派发）；测试无论是否携带标签都返回 50079（服务端未注入）。

结论：**执行能力是平台账号开通问题，不是客户端问题**。生产需为账号开通：engineconn 节点 Linux 用户 `demo-user`、HDFS 家目录 `/user/demo-user`、Yarn/Hive 队列权限；测试环境需修复网关 `UserCreatorLabel` 注入。开通后同一条 `entrance/execute` → `jobhistory` → `/filesystem/openFile` 链路即可返回数据。

### 8.3 数据血缘：服务未部署

`/dss/data/governance/asset/*`（`hiveSummary`、`hiveTbl/search`、`hiveTbl/{guid}/lineage` 等）在生产与测试均返回 Spring 404；bundle 中血缘仅此一族路径，无备选服务。工作台侧边栏与顶部导航也不含「数据地图」入口。

### 8.4 数据开发流程 / 工作流：无项目、模块未启用

`getAllProjects` 返回空列表（UI「项目列表：暂无数据」）；首页「应用开发流程」需求/设计/开发/调试/生产全部为禁用「敬请期待」；`getAllOrchestrator` 需要 `projectId`，无项目可用。侧边栏仅下挂「UDF管理」一项。

### 8.5 前端数据接口盘点

生产 bundle 中 `/datasource/*` 接口共 10 个：`all`、`columns`、`dbs`、`displaysql`、`getTableBaseInfo`、`getTableFieldsInfo`、`getTableStatisticInfo`、`partitions`、`size`、`tables`。其中 8 个已在插件中实现；`displaysql`（POST，DDL 生成，参数形状未定）与 `size` 未实现。**bundle 中不存在任何表数据预览类接口**，数据查看完全依赖 Scriptis/Linkis 执行。

### 8.6 调查期间遗留的探测任务

生产任务 297769（早前探针）已 kill，状态 Cancelled；本轮所有探针任务均为 Failed，无运行中残留。

## 9. v0.2.0 变更与验证（2026-11-30）

### 9.1 变更内容

- 新增第 10 个 MCP 工具 `execute_sql`：Linkis 提交（`entrance/execute`，请求形状照抄生产前端抓包）→ 状态轮询（`entrance/{execID}/status`，2 秒间隔）→ 任务历史（`jobhistory/list`）→ 成功时按前端同款链路读取结果首页（`filesystem/getDirFileTrees` → `filesystem/openFile`）。
- 客户端只读校验：仅放行 SELECT / SHOW / DESC / DESCRIBE / EXPLAIN / WITH / USE，逐条（按 `;` 拆分）校验首关键字，写语句在客户端拒绝、不触达上游。
- 工具成功返回 `{status, taskID, execID, engine, runType, elapsedSeconds, errCode, errDesc, resultPath, result}`；任务失败是正常返回（如实报告平台错误），传输/接口错误才标记 `isError`。
- 工作台新增「查询」页签（SQL 输入、引擎与等待时长、结果表格/错误/原始 JSON），表结构页新增「查询该表前 100 行」快捷按钮。
- 版本 `0.1.0` → `0.2.0`（package.json / manifest.json / main.go 三处一致）。

### 9.2 静态与单元测试

| 检查 | 结果 |
| --- | --- |
| `gofmt -l internal .` | 无输出 |
| `go vet ./...` | 通过 |
| `go test ./...` | `internal/dss`、`internal/rpc` 通过（新增 RunSQL 成功/失败/超时、只读守卫、execute_sql 端到端 fake 用例） |
| `node scripts/check-version.mjs` | `version check ok: 0.2.0` |
| UI `<script>` `node --check` | 通过 |

### 9.3 fake DSS probe（35 项）

`python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dss`：**PROBE PASS**。新增 7 项：`execute_sql` 拒绝写语句（且不触达 entrance）、缺 sql 拒绝、成功返回 Succeed + `headRows/bodyRows`、提交体为 hive/hql 且不含 labels、轮询至终态（2 次状态查询）、平台失败（22004）如实返回且非工具错误、10 工具清单。

### 9.4 真实环境 E2E（构建二进制与包内二进制各一轮，结果一致）

| 环境 | 用例 | 结果 |
| --- | --- | --- |
| 生产（dss-prod.example.com:8085，demo-user） | 元数据 8 工具（工作空间/库/表/结构/统计/分区/UDF） | 全部 PASS（库 57+、`demo_db` 3 张表） |
| 生产 | `execute_sql("select * from demo_db.demo_table limit 5", maxWait=60)` | 2 秒返回 `status=Failed`、`errCode=22004`、`errDesc=用户demo-user在机器不存在，请确认是否申请了相关权限`、`resultPath=hdfs:///tmp/linkis/demo-user/.../297785`；`isError` 为空（正常返回） |
| 生产 | `execute_sql("drop table ...")` | `isError=true`：`invalid_params: 仅允许只读语句...`，未提交任务 |
| 测试（dss-test.example.com:8085，demo-test） | 元数据 7 工具 | 全部 PASS（库 136） |
| 测试 | 同上 select | `isError=true`：`api: DSS 返回 HTTP 400：...LabelCheckException: errCode: 50079 ... UserCreatorLabel must be need`（入口即拒绝，如实透出平台错误） |

说明：状态轮询使用与前端一致的原始 execID 路径（Go `PathEscape` 对 `:` 不转义，已实测）；任务历史在终态后可能延迟落库，实现为等待一个轮询间隔后重试一次，仍缺失时返回 `taskWarning`，该分支由单测覆盖（`TestRunSQLWarnsWhenJobRecordMissing`）。

结论：`execute_sql` 的提交 / 轮询 / 错误透传 / 只读拦截链路已在生产真实环境验证；**结果数据读取（openFile 分支）仅经 fake DSS 单测与 probe 覆盖，待平台为账号开通引擎权限后在真实环境补验**。另注：结果目录位于 `/tmp/linkis/<user>/...`（用户自有路径），但同域 `/tmp/linkis/log` 此前实测对普通用户不可读（`dss:supergroup drwxr-x---`），结果读取是否受 HDFS 权限影响需待引擎权限开通后用真实查询验证。

### 9.5 工作台 UI（mock 桥）

Chrome 注入 `window.dbxPlugin` mock 后实测：表结构页「查询该表前 100 行」正确回填 `select * from demo_db.demo_table limit 100` 并切换页签；失败路径渲染状态与「平台错误 22004 ...」并显示原始 JSON；成功路径渲染 2 列表格（id/name，2 行）与「共 2 行 · 路径」页脚；5 次 invoke 全部携带 connectionId，无 JS 报错。

### 9.6 打包与安装

- 产物：`dist/io.github.jianfeigan.dss-0.2.0-darwin-arm64.dbxp`，`5,525,839` 字节
- SHA256：`242c7d62eb4707eba6ac779dd99afb606766074fce6ce2ecea2dee050835ce6b`（与 artifact.json 一致）
- 包内 checksums.json 5/5 重算通过；包内文本文件无 `{{` 占位符
- 包内二进制重跑 probe：35 项 PASS；包内二进制重跑生产/测试 E2E：元数据全部 PASS、22004/50079 如实返回、只读拦截生效
- 已安装到本机 DBX：`versions/0.2.0/`（二进制哈希与包内一致），activation sequence 4；DBX 重启后生效（需用户操作；正式安装建议走插件中心从 `.dbxp` 安装）
