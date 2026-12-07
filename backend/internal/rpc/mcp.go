package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	mcpToolListWorkspaces  = "list_workspaces"
	mcpToolListProjects    = "list_projects"
	mcpToolListDatabases   = "list_databases"
	mcpToolListTables      = "list_tables"
	mcpToolSearchTables    = "search_tables"
	mcpToolGetTableSchema  = "get_table_schema"
	mcpToolTableStatistics = "get_table_statistics"
	mcpToolListPartitions  = "list_partitions"
	mcpToolListUDFs        = "list_udfs"
	mcpToolExecuteSQL      = "execute_sql"
)

type mcpToolSpec struct {
	Name        string
	Description string
	Schema      map[string]any
}

func mcpToolSpecs() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        mcpToolListWorkspaces,
			Description: "列出当前 DSS 账号可见的工作空间（只读），返回 id、名称、类型与创建信息。",
			Schema:      mcpSchema(nil),
		},
		{
			Name: "list_projects",
			Description: "列出工作空间内的项目（只读）。workspaceId 可省略：账号只有一个工作空间时会自动使用它。" +
				"项目是 DSS 数据开发流程的入口。",
			Schema: mcpSchema(map[string]any{
				"workspaceId": mcpIntProp("工作空间 ID，来自 list_workspaces。", 1, 1000000),
			}),
		},
		{
			Name:        mcpToolListDatabases,
			Description: "列出 DSS 数据平台可见的 Hive 数据库名（只读）。",
			Schema:      mcpSchema(nil),
		},
		{
			Name:        mcpToolListTables,
			Description: "列出指定数据库下的表（只读），返回表名、是否视图、创建者与时间。",
			Schema: mcpSchema(map[string]any{
				"database": mcpStringProp("数据库名，来自 list_databases。"),
			}, "database"),
		},
		{
			Name: "search_tables",
			Description: "按库名或表名模糊搜索数据表（只读），用于 AI 只记得表名片段时定位库表。" +
				"返回 database、table、isView 等字段，limit 默认 50。",
			Schema: mcpSchema(map[string]any{
				"keyword": mcpStringProp("库名或表名关键字，忽略大小写。"),
				"limit":   mcpIntProp("返回条数，默认 50，最大 500。", 1, 500),
			}, "keyword"),
		},
		{
			Name:        "get_table_schema",
			Description: "返回表结构与基础信息（只读）：数据库、表名、创建者、注释、是否分区表、字段名/类型/注释/分区标记。",
			Schema: mcpSchema(map[string]any{
				"database": mcpStringProp("数据库名。"),
				"table":    mcpStringProp("表名。"),
			}, "database", "table"),
		},
		{
			Name: "get_table_statistics",
			Description: "返回表统计信息（只读）：行数、文件数、存储大小、分区数、字段数、最后更新时间与分区摘要。" +
				"数据依赖 Hive 元数据统计，可能为 0；partitionSort 默认 desc。",
			Schema: mcpSchema(map[string]any{
				"database":      mcpStringProp("数据库名。"),
				"table":         mcpStringProp("表名。"),
				"pageSize":      mcpIntProp("分区摘要分页大小，默认 20，最大 1000。", 1, 1000),
				"pageNow":       mcpIntProp("分区摘要页码，默认 1。", 1, 100000),
				"partitionSort": mcpStringProp("分区排序，如 desc / asc，默认 desc。"),
			}, "database", "table"),
		},
		{
			Name:        mcpToolListPartitions,
			Description: "返回表的分区信息（只读）：是否分区表、分区字段与分区列表（存在时）。",
			Schema: mcpSchema(map[string]any{
				"database": mcpStringProp("数据库名。"),
				"table":    mcpStringProp("表名。"),
			}, "database", "table"),
		},
		{
			Name:        mcpToolListUDFs,
			Description: "返回当前账号可见的 UDF 树（只读），包含 UDF 名称、类型与说明。",
			Schema:      mcpSchema(nil),
		},
		{
			Name: "execute_sql",
			Description: "通过 DSS 的 Linkis 引擎执行只读 SQL（SELECT / SHOW / DESC / EXPLAIN / WITH / USE，可用分号分隔多条），" +
				"提交任务并等待终态，返回执行状态、任务 ID、错误码与错误描述；成功时附带结果首页数据（headRows/bodyRows）。" +
				"执行能力依赖平台为该 DSS 账号开通引擎机器权限：未开通时返回平台错误（如 22004 用户不在机器 / 50079 缺少 UserCreatorLabel），" +
				"这不是插件故障。默认 hive 引擎、最长等待 60 秒。",
			Schema: mcpSchema(map[string]any{
				"sql":            mcpStringProp("只读 SQL 语句，例如 select * from db.table limit 100。"),
				"engine":         mcpStringProp("执行引擎，默认 hive；可选 spark / python 等。"),
				"runType":        mcpStringProp("运行类型，默认按引擎推断（hive→hql，python→py，其他→sql）。"),
				"maxWaitSeconds": mcpIntProp("等待任务终态的最长秒数，默认 60，范围 5-300。", 5, 300),
				"resultPageSize": mcpIntProp("成功时读取的结果行数上限，默认 100，最大 5000。", 1, 5000),
			}, "sql"),
		},
	}
}

func mcpToolDefinitions() []map[string]any {
	specs := mcpToolSpecs()
	definitions := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		definitions = append(definitions, map[string]any{
			"name":        spec.Name,
			"description": spec.Description,
			"inputSchema": spec.Schema,
			"annotations": map[string]any{"readOnlyHint": true},
		})
	}
	return definitions
}

var mcpToolNames = func() map[string]struct{} {
	names := map[string]struct{}{}
	for _, spec := range mcpToolSpecs() {
		names[spec.Name] = struct{}{}
	}
	return names
}()

func mcpToolsResult() map[string]any {
	return map[string]any{"tools": mcpToolDefinitions()}
}

// mcpCall 是 MCP 桥接入口；只做白名单分发，不把 tool 当作任意 RPC 方法名透传。
func (s *Service) mcpCall(ctx context.Context, request Request) (any, *Error) {
	tool := strings.TrimSpace(request.Tool)
	if _, known := mcpToolNames[tool]; !known {
		return mcpErrorResult(fmt.Sprintf("未知的 MCP 工具: %s", tool)), nil
	}

	var args Request
	if len(bytes.TrimSpace(request.Arguments)) > 0 {
		if err := json.Unmarshal(request.Arguments, &args); err != nil {
			return mcpErrorResult("参数格式错误: " + err.Error()), nil
		}
	}

	if lifecycle := bytes.TrimSpace(request.Lifecycle); len(lifecycle) > 0 && string(lifecycle) != "null" {
		var connection Request
		if err := json.Unmarshal(lifecycle, &connection); err != nil {
			return mcpErrorResult("连接生命周期参数格式错误: " + err.Error()), nil
		}
		connection.ConnectionID = firstNonEmpty(connection.ConnectionID, connection.Connection.ID, args.ConnectionID)
		if _, connectErr := s.connect(ctx, connection); connectErr != nil {
			return mcpErrorResult(connectErr.Message), nil
		}
		if args.ConnectionID == "" {
			args.ConnectionID = connection.ConnectionID
		}
	}
	if args.ConnectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			args.ConnectionID = onlyID
		}
	}
	if args.ConnectionID == "" {
		return mcpErrorResult("缺少 DSS 连接：请先在 DBX 中打开该连接，再调用本工具"), nil
	}

	switch tool {
	case mcpToolListWorkspaces:
		return mcpDispatchResult(s.workspaces(ctx, args))
	case mcpToolListProjects:
		return mcpDispatchResult(s.projects(ctx, args))
	case mcpToolListDatabases:
		return mcpDispatchResult(s.databases(ctx, args))
	case mcpToolListTables:
		return mcpDispatchResult(s.tables(ctx, args))
	case mcpToolSearchTables:
		return mcpDispatchResult(s.searchTables(ctx, args))
	case mcpToolGetTableSchema:
		return mcpDispatchResult(s.tableSchema(ctx, args))
	case mcpToolTableStatistics:
		return mcpDispatchResult(s.tableStatistics(ctx, args))
	case mcpToolListPartitions:
		return mcpDispatchResult(s.partitions(ctx, args))
	case mcpToolListUDFs:
		return mcpDispatchResult(s.udfs(ctx, args))
	case mcpToolExecuteSQL:
		return mcpDispatchResult(s.executeSQL(ctx, args))
	default:
		return mcpErrorResult(fmt.Sprintf("未实现的 MCP 工具: %s", tool)), nil
	}
}

func mcpDispatchResult(result any, rpcErr *Error) (any, *Error) {
	if rpcErr != nil {
		return mcpErrorResult(rpcErr.Message), nil
	}
	return mcpTextResult(result), nil
}

func mcpTextResult(value any) map[string]any {
	text := "{}"
	if value != nil {
		if data, err := json.Marshal(value); err == nil {
			text = string(data)
		}
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

func mcpErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ---------- Schema 辅助 ----------

func mcpSchema(properties map[string]any, required ...string) map[string]any {
	props := map[string]any{
		"connectionId": mcpStringProp("DBX 连接 ID，由宿主自动注入；调用方无需填写。"),
	}
	for key, value := range properties {
		props[key] = value
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpStringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpIntProp(description string, minimum, maximum int) map[string]any {
	return map[string]any{
		"type":        "integer",
		"description": description,
		"minimum":     minimum,
		"maximum":     maximum,
	}
}
