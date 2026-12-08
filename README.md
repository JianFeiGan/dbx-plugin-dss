# DSS 查询 · DBX 插件

在 DBX 内连接 DataSphere Studio（DSS）管理台，浏览工作空间、项目、Hive 库表、表结构、表统计、分区与 UDF，提交只读 SQL 查询，并通过只读 MCP 工具供外部 AI 调用。

- 插件 ID：`io.github.jianfeigan.dss`
- 连接类型：`dss-mcp`
- 版本：`0.2.2`
- 形态：Go sidecar + 单文件静态工作台
- 许可证：Apache-2.0

## 功能

| 能力 | 说明 |
| --- | --- |
| 连接 | DSS 账号密码登录；Cookie 会话保存在 sidecar 内存；会话失效自动重登一次 |
| 工作台 | 「数据库」页签：库表浏览、表结构 / 统计 / 分区、一键查询前 100 行；「查询」页签：只读 SQL 执行与结果表格；「工作空间」页签：工作空间与项目；「UDF」页签：UDF 树 |
| 安全 | 全部为读接口；SQL 执行带只读关键字校验（写语句在客户端即被拒绝）；账号密码只在 sidecar 内存中使用，不落盘、不写日志 |

## MCP 工具

| 工具 | 作用 | DSS API | 访问 |
| --- | --- | --- | --- |
| `list_workspaces` | 列出当前账号可见的工作空间 | `GET /api/rest_j/v1/dss/framework/workspace/workspaces` | 只读 |
| `list_projects` | 列出工作空间内项目；只有一个工作空间时可省略 `workspaceId` | `POST /api/rest_j/v1/dss/framework/project/getAllProjects` | 只读 |
| `list_databases` | 列出 Hive 数据库名 | `GET /api/rest_j/v1/datasource/dbs` | 只读 |
| `list_tables` | 列出指定数据库下的表 | `GET /api/rest_j/v1/datasource/tables?database=` | 只读 |
| `search_tables` | 按库名或表名片段模糊搜索，默认 50 条、最大 500 | `GET /api/rest_j/v1/datasource/all` | 只读 |
| `get_table_schema` | 表基础信息 + 字段定义（名称、类型、注释、分区标记） | `GET /datasource/getTableBaseInfo` + `GET /datasource/getTableFieldsInfo` | 只读 |
| `get_table_statistics` | 行数、文件数、存储大小、分区数、字段数、更新时间与分区摘要 | `GET /datasource/getTableStatisticInfo` | 只读 |
| `list_partitions` | 是否分区表与分区信息 | `GET /datasource/partitions` | 只读 |
| `list_udfs` | 当前账号可见的 UDF 树 | `POST /api/rest_j/v1/udf/all` | 只读 |
| `execute_sql` | 提交只读 SQL（SELECT / SHOW / DESC / EXPLAIN / WITH / USE），返回状态、错误码与结果首页数据 | `POST /api/rest_j/v1/entrance/execute` + `GET /entrance/{execID}/status` + `GET /jobhistory/list` + `GET /filesystem/openFile` | 只读 |

说明：

- 所有接口前缀为 `/api/rest_j/v1`，DSS 返回统一 envelope `{method,status,message,data}`；`status=0` 为成功，会话失效时返回 401 或 `status=-1`。
- `get_table_schema` 的 `fields` 保留 DSS 原始字段结构；`get_table_statistics` 原样返回 `tableStatisticInfo` / `partitionList`。
- `list_partitions` 原样返回 `partitionInfo`，例如 `{"partitionInfo":{"isPartition":false,"tableName":"db.table"}}`。
- `search_tables` 会下载完整库表清单后在本地过滤，适合按片段定位库表；表很多时注意 `limit`。
- `execute_sql` 仅支持 SQL 引擎 `hive`（默认）/ `spark`，运行类型由引擎固定推导（不接受调用方指定）；只读校验按分号逐条检查首关键字，并拒绝语句任意位置出现的 INSERT/OVERWRITE/CREATE/DROP/ALTER 等写关键字（字符串字面量除外）。最长等待 60 秒（可调 5–300 秒）；任务失败不是工具错误，会如实返回 `status=Failed` 与 `errCode`/`errDesc`；成功时按与 DSS 前端相同的链路读取结果首页（`headRows` / `bodyRows` / `totalLine`）。只读校验只是客户端第一道防线，真正的边界是 DSS 账号自身权限。

## 连接配置

| 字段 | 说明 |
| --- | --- |
| DSS 管理台地址 | 填写你的 DSS 管理台地址（可带路径，插件会归一化到站点根） |
| 用户名 | DSS 账号 |
| 密码 | DSS 密码；仅保存在本机 sidecar 内存 |
| 请求超时 | 默认 30 秒 |
| 跳过 TLS 证书校验 | 仅内网自签证书场景开启 |

`base_url` 缺失时回退到 DBX 连接的主机 / 端口（`scheme` 可配置，默认 `http`）。

## 范围与限制

当前版本提供**元数据只读浏览 + 只读 SQL 提交**，以下能力受平台环境限制：

- **SQL 执行的数据返回依赖平台账号权限**：`execute_sql` 的实现链路（提交 → 轮询 → 任务历史 → 结果读取）已完成并在生产实测；但两个现有环境当前都未给账号开通引擎执行权限——生产报 `22004 用户demo-user在机器不存在`（DSS 平台自己的 Scriptis 界面同样失败），测试环境入口报 `50079 UserCreatorLabel must be need`（服务端未注入标签）。管理员为账号开通 engineconn 机器权限与 HDFS 家目录（`80003`）后，本工具可直接返回数据，无需改插件。
- **数据血缘 / 数据开发流程**：生产与测试环境的 `/dss/data/governance/asset/*` 均 404（服务未部署）；工作空间无项目、流程步骤全部禁用，因此未实现。详情见 `docs/test-evidence.md` 第 8 节。
- **生产环境**：插件对 DSS 地址无硬编码，测试与生产环境都可用；生产凭证不进仓库、不进日志。

## 构建与验证

```bash
cd backend
gofmt -l internal
go vet ./...
go test ./...
go build -trimpath -ldflags="-s -w" -o bin/dbx-plugin-dss .
cd ..
python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dss
node scripts/check-version.mjs

# 打包（需要 Go 在 PATH）
npx --yes @dbx-app/plugin-cli@0.1.9 package .
```

`scripts/probe-mcp.py` 使用本地 fake DSS 覆盖 37 项检查：10 个只读工具、登录与 Cookie 会话、单次重登、工作空间自动选择、搜索过滤与 limit、统计参数钳制、`execute_sql` 的只读拦截（含非 SQL 引擎与 WITH-INSERT）/ 提交 / 轮询 / 结果读取 / 平台错误返回，缺参与未知工具拒绝等。

### 打包产物

发布由 GitHub Release 触发（`.github/workflows/plugin-release.yml` 调用官方 reusable workflow），自动为 5 个平台构建未签名 `.dbxp` 与 `artifact.json`，见 [Releases](https://github.com/JianFeiGan/dbx-plugin-dss/releases)。

安装：DBX 插件中心 → 设置 → 允许未签名开发包 → 从文件安装对应 `.dbxp`。

## 真实联调

测试环境 `http://dss-test.example.com:8085`、账号 `demo-test`（sidecar 实测，2026-11-30）：

- `connection/test`：登录成功，可见 1 个工作空间
- `list_workspaces`：工作空间 `DSS`（id 225）
- `list_databases`：136 个数据库
- `list_tables(database=demo_db)`：1 张表 `demo_table`
- `get_table_schema`：27 个字段
- `get_table_statistics`：返回 `fieldsNum=27`、`rowNum=0`、`tableSize="0.0 B"`
- `list_partitions`：`{"partitionInfo":{"isPartition":false,"tableName":"demo_db.demo_table"}}`
- `search_tables(keyword=demo)`：返回 50 条（命中 limit）
- `list_udfs`：返回空 UDF 树（当前账号无可见 UDF）
- `execute_sql`：平台拒绝，如实返回 `50079 UserCreatorLabel must be need`（入口 HTTP 400）

生产环境 `http://dss-prod.example.com:8085`、账号 `demo-user`（2026-11-30）：

- 元数据 9 工具全部可用（库 57+、`demo_db` 3 张表）
- `execute_sql`：提交成功（taskID 297783），2 秒内返回 `status=Failed`、`errCode=22004`、`errDesc=用户demo-user在机器不存在，请确认是否申请了相关权限`；只读拦截对 `drop table` 直接拒绝且不触达上游
