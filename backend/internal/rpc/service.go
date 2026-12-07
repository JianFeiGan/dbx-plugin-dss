package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jianfeigan/dbx-plugin-dss/internal/dss"
)

const pluginID = "io.github.jianfeigan.dss"

// Error 是 RPC 层的统一错误。
type Error struct {
	Code    int
	Kind    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Request 合并 DBX 生命周期请求与插件方法参数。
type Request struct {
	ConnectionID string `json:"connectionId"`
	Connection   struct {
		ID                string         `json:"id"`
		Name              string         `json:"name"`
		Host              string         `json:"host"`
		Port              int            `json:"port"`
		Username          string         `json:"username"`
		Password          string         `json:"password"`
		ExternalConfig    map[string]any `json:"external_config"`
		Secrets           map[string]any `json:"secrets"`
		ConnectionSecrets map[string]any `json:"connection_secrets"`
	} `json:"connection"`
	Runtime struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"runtime"`
	Secrets map[string]any `json:"secrets"`

	WorkspaceID   int    `json:"workspaceId"`
	Database      string `json:"database"`
	Table         string `json:"table"`
	Keyword       string `json:"keyword"`
	Limit         int    `json:"limit"`
	PageSize      int    `json:"pageSize"`
	PageNow       int    `json:"pageNow"`
	PartitionSort string `json:"partitionSort"`

	SQL            string `json:"sql"`
	Engine         string `json:"engine"`
	MaxWaitSeconds int    `json:"maxWaitSeconds"`
	ResultPageSize int    `json:"resultPageSize"`

	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Lifecycle json.RawMessage `json:"lifecycle"`
}

// Service 管理每个 DBX 连接对应的 DSS 会话。
type Service struct {
	mu       sync.Mutex
	sessions map[string]*dss.Client
}

func NewService() *Service {
	return &Service{sessions: map[string]*dss.Client{}}
}

func (s *Service) Handle(ctx context.Context, method string, raw json.RawMessage) (any, *Error) {
	var request Request
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, invalidParams("invalid request parameters")
		}
	}
	if strings.TrimSpace(request.ConnectionID) == "" {
		request.ConnectionID = strings.TrimSpace(request.Connection.ID)
	}

	switch method {
	case "mcp/tools":
		return mcpToolsResult(), nil
	case "mcp/call":
		return s.mcpCall(ctx, request)
	case "connection/test":
		return s.testConnection(ctx, request)
	case "connection/connect":
		return s.connect(ctx, request)
	case "connection/disconnect":
		return s.disconnect(request)
	case "dss/ping":
		return map[string]any{"ok": true, "plugin": pluginID, "language": "go", "connectionId": request.ConnectionID}, nil
	case "dss/workspaces":
		return s.workspaces(ctx, request)
	case "dss/projects":
		return s.projects(ctx, request)
	case "dss/databases":
		return s.databases(ctx, request)
	case "dss/tables":
		return s.tables(ctx, request)
	case "dss/searchTables":
		return s.searchTables(ctx, request)
	case "dss/tableSchema":
		return s.tableSchema(ctx, request)
	case "dss/tableStatistics":
		return s.tableStatistics(ctx, request)
	case "dss/partitions":
		return s.partitions(ctx, request)
	case "dss/udfs":
		return s.udfs(ctx, request)
	case "dss/executeSql":
		return s.executeSQL(ctx, request)
	default:
		return nil, &Error{Code: -32601, Kind: "method_not_found", Message: "method_not_found: " + method}
	}
}

func (s *Service) testConnection(ctx context.Context, request Request) (any, *Error) {
	client, buildErr := buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	defer client.CloseIdleConnections()
	if loginErr := client.EnsureSession(ctx); loginErr != nil {
		return nil, mapError(loginErr)
	}
	workspaces, listErr := client.ListWorkspaces(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{
		"success":        true,
		"message":        "已连接 DSS",
		"baseURL":        client.BaseURL(),
		"username":       client.UserName(),
		"workspaceCount": len(workspaces),
	}, nil
}

func (s *Service) connect(ctx context.Context, request Request) (any, *Error) {
	connectionID := strings.TrimSpace(request.ConnectionID)
	if connectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			connectionID = onlyID
		} else {
			return nil, invalidParams("missing connection id; reopen the connection from DBX")
		}
	}
	client, err := s.resolveClient(connectionID, request)
	if err != nil {
		return nil, err
	}
	if loginErr := client.EnsureSession(ctx); loginErr != nil {
		return nil, mapError(loginErr)
	}
	return map[string]any{
		"success":      true,
		"connectionId": connectionID,
		"message":      "已连接 DSS",
		"baseURL":      client.BaseURL(),
	}, nil
}

func (s *Service) resolveClient(connectionID string, request Request) (*dss.Client, *Error) {
	s.mu.Lock()
	existing := s.sessions[connectionID]
	s.mu.Unlock()
	if existing != nil {
		return existing, nil
	}
	client, buildErr := buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	s.mu.Lock()
	if current := s.sessions[connectionID]; current != nil {
		s.mu.Unlock()
		client.CloseIdleConnections()
		return current, nil
	}
	s.sessions[connectionID] = client
	s.mu.Unlock()
	return client, nil
}

func (s *Service) disconnect(request Request) (any, *Error) {
	s.mu.Lock()
	current := s.sessions[request.ConnectionID]
	delete(s.sessions, request.ConnectionID)
	s.mu.Unlock()
	if current != nil {
		current.CloseIdleConnections()
	}
	return map[string]any{"success": true}, nil
}

// ---------- 工作空间与项目 ----------

func (s *Service) workspaces(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	items, listErr := client.ListWorkspaces(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"workspaces": items, "total": len(items)}, nil
}

func (s *Service) projects(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	workspaceID, resolveErr := resolveWorkspaceID(ctx, client, request.WorkspaceID)
	if resolveErr != nil {
		return nil, resolveErr
	}
	items, listErr := client.ListProjects(ctx, workspaceID)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"workspaceId": workspaceID, "projects": items, "total": len(items)}, nil
}

func resolveWorkspaceID(ctx context.Context, client *dss.Client, workspaceID int) (int, *Error) {
	if workspaceID > 0 {
		return workspaceID, nil
	}
	items, err := client.ListWorkspaces(ctx)
	if err != nil {
		return 0, mapError(err)
	}
	if len(items) == 1 {
		if id, ok := intValue(items[0]["id"]); ok && id > 0 {
			return id, nil
		}
	}
	return 0, invalidParams("workspaceId is required（当前账号可见 0 个或多个工作空间，请先调用 list_workspaces 获取 id）")
}

// ---------- 数据库与表 ----------

func (s *Service) databases(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	names, listErr := client.ListDatabases(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"databases": names, "total": len(names)}, nil
}

func (s *Service) tables(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	database := strings.TrimSpace(request.Database)
	if database == "" {
		return nil, invalidParams("database is required")
	}
	items, listErr := client.ListTables(ctx, database)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"database": database, "tables": items, "total": len(items)}, nil
}

func (s *Service) searchTables(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	keyword := strings.TrimSpace(request.Keyword)
	if keyword == "" {
		return nil, invalidParams("keyword is required（按库名或表名模糊搜索）")
	}
	limit := clampLimit(request.Limit, 50, 500)
	items, searchErr := client.SearchTables(ctx, keyword, limit)
	if searchErr != nil {
		return nil, mapError(searchErr)
	}
	return map[string]any{"keyword": keyword, "tables": items, "total": len(items), "limit": limit}, nil
}

func (s *Service) tableSchema(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	database, table, paramsErr := requireTable(request)
	if paramsErr != nil {
		return nil, paramsErr
	}
	schema, schemaErr := client.TableSchema(ctx, database, table)
	if schemaErr != nil {
		return nil, mapError(schemaErr)
	}
	return schema, nil
}

func (s *Service) tableStatistics(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	database, table, paramsErr := requireTable(request)
	if paramsErr != nil {
		return nil, paramsErr
	}
	pageSize := clampLimit(request.PageSize, 20, 1000)
	pageNow := request.PageNow
	if pageNow <= 0 {
		pageNow = 1
	}
	partitionSort := strings.TrimSpace(request.PartitionSort)
	if partitionSort == "" {
		partitionSort = "desc"
	}
	stats, statsErr := client.TableStatistics(ctx, database, table, pageSize, pageNow, partitionSort)
	if statsErr != nil {
		return nil, mapError(statsErr)
	}
	return stats, nil
}

func (s *Service) partitions(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	database, table, paramsErr := requireTable(request)
	if paramsErr != nil {
		return nil, paramsErr
	}
	info, infoErr := client.ListPartitions(ctx, database, table)
	if infoErr != nil {
		return nil, mapError(infoErr)
	}
	return info, nil
}

func (s *Service) udfs(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	data, listErr := client.ListUDFs(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return data, nil
}

// ---------- 只读 SQL 执行 ----------

// sqlEngineRunTypes 是 execute_sql 允许的引擎白名单与固定的运行类型。
// 只开放 SQL 引擎：python/shell 等代码引擎会让 SQL 文本变成任意代码执行入口。
var sqlEngineRunTypes = map[string]string{
	"hive":  "hql",
	"spark": "sql",
}

func (s *Service) executeSQL(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	sqlText := strings.TrimSpace(request.SQL)
	if sqlText == "" {
		return nil, invalidParams("sql is required（单条或分号分隔的只读 SQL）")
	}
	if !readOnlySQL(sqlText) {
		return nil, invalidParams("仅允许只读语句（SELECT / SHOW / DESC / DESCRIBE / EXPLAIN / WITH / USE），且不得包含 INSERT/OVERWRITE/CREATE/DROP/ALTER 等写关键字，请改写 SQL")
	}
	engine := strings.ToLower(strings.TrimSpace(request.Engine))
	if engine == "" {
		engine = "hive"
	}
	runType, supported := sqlEngineRunTypes[engine]
	if !supported {
		return nil, invalidParams("execute_sql 仅支持 SQL 引擎（hive / spark），不支持：" + engine)
	}
	maxWaitSeconds := request.MaxWaitSeconds
	if maxWaitSeconds <= 0 {
		maxWaitSeconds = 60
	}
	if maxWaitSeconds < 5 {
		maxWaitSeconds = 5
	}
	if maxWaitSeconds > 300 {
		maxWaitSeconds = 300
	}
	pageSize := clampLimit(request.ResultPageSize, 100, 5000)
	execution, runErr := client.RunSQL(ctx, sqlText, engine, runType, time.Duration(maxWaitSeconds)*time.Second, pageSize)
	if runErr != nil {
		return nil, mapError(runErr)
	}
	return execution, nil
}

var readOnlySQLKeywords = map[string]struct{}{
	"select":   {},
	"show":     {},
	"desc":     {},
	"describe": {},
	"explain":  {},
	"with":     {},
	"use":      {},
}

// readOnlySQLWriteWords 只要出现在语句里（任意位置）就判定为非只读，
// 覆盖 WITH ... INSERT INTO、SELECT ... FROM 之后拼接的写语句等首关键字无法发现的形式。
var readOnlySQLWriteWords = map[string]struct{}{
	"insert": {}, "overwrite": {}, "update": {}, "delete": {}, "merge": {}, "replace": {},
	"create": {}, "drop": {}, "alter": {}, "truncate": {}, "rename": {},
	"load": {}, "msck": {}, "grant": {}, "revoke": {}, "set": {}, "add": {},
	"dfs": {}, "export": {}, "import": {},
}

// readOnlySQL 逐条校验（按分号切分）：首关键字必须在白名单内，且语句中不得出现写关键字。
// 字符串字面量会先被剥掉再扫描，避免 'update' 这类字面量误判。
// 真正的边界仍是 DSS 账号自身权限，这里只是一道客户端防线。
func readOnlySQL(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, statement := range strings.Split(trimmed, ";") {
		statement = strings.TrimSpace(statement)
		for strings.HasPrefix(statement, "--") {
			index := strings.IndexByte(statement, '\n')
			if index < 0 {
				statement = ""
				break
			}
			statement = strings.TrimSpace(statement[index+1:])
		}
		if statement == "" {
			continue
		}
		lowered := strings.ToLower(statement)
		fields := strings.Fields(lowered)
		keyword := strings.TrimLeft(fields[0], "(")
		if _, allowed := readOnlySQLKeywords[keyword]; !allowed {
			return false
		}
		switch keyword {
		case "show", "desc", "describe":
			// SHOW CREATE TABLE / DESCRIBE 等本身只读，不做写关键字扫描。
			continue
		}
		code := stripQuotedLiterals(lowered)
		words := strings.FieldsFunc(code, func(r rune) bool {
			return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '_'
		})
		hasSelect := false
		for _, word := range words {
			if word == "select" {
				hasSelect = true
			}
			if _, forbidden := readOnlySQLWriteWords[word]; forbidden {
				return false
			}
		}
		if keyword == "with" && !hasSelect {
			return false
		}
	}
	return true
}

// stripQuotedLiterals 把单/双引号字符串与反引号标识符替换为空格，便于扫描关键字。
func stripQuotedLiterals(sql string) string {
	var out strings.Builder
	out.Grow(len(sql))
	for i := 0; i < len(sql); {
		switch c := sql[i]; c {
		case '\'', '"', '`':
			quote := c
			i++
			for i < len(sql) {
				if sql[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if sql[i] == quote {
					if i+1 < len(sql) && sql[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			out.WriteByte(' ')
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

func requireTable(request Request) (string, string, *Error) {
	database := strings.TrimSpace(request.Database)
	table := strings.TrimSpace(request.Table)
	if database == "" || table == "" {
		return "", "", invalidParams("database and table are required")
	}
	return database, table, nil
}

// ---------- 会话与配置 ----------

func (s *Service) session(connectionID string) (*dss.Client, *Error) {
	if strings.TrimSpace(connectionID) == "" {
		if _, current := s.onlySession(); current != nil {
			return current, nil
		}
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 无法确定连接（未建立或多连接并存），请从 DBX 重新打开该连接"}
	}
	s.mu.Lock()
	current := s.sessions[connectionID]
	s.mu.Unlock()
	if current == nil {
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 连接尚未建立，请重新打开该 DSS 连接"}
	}
	return current, nil
}

func (s *Service) onlySession() (string, *dss.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) != 1 {
		return "", nil
	}
	for id, current := range s.sessions {
		return id, current
	}
	return "", nil
}

func buildClient(request Request) (*dss.Client, *Error) {
	baseURL, err := resolveEndpoint(request)
	if err != nil {
		return nil, err
	}
	client, clientErr := dss.NewClient(dss.Config{
		BaseURL:            baseURL,
		Username:           connectionUsername(request),
		Password:           connectionPassword(request),
		Timeout:            time.Duration(configInt(request.Connection.ExternalConfig, "timeout_secs", 30)) * time.Second,
		InsecureSkipVerify: configBool(request.Connection.ExternalConfig, "insecure_skip_verify", false),
	})
	if clientErr != nil {
		return nil, mapError(clientErr)
	}
	return client, nil
}

// resolveEndpoint 优先使用 base_url；缺失时回退到 DBX 连接的主机与端口。
func resolveEndpoint(request Request) (string, *Error) {
	baseURL := strings.TrimSpace(configString(request.Connection.ExternalConfig, "base_url", ""))
	if baseURL != "" {
		if !strings.Contains(baseURL, "://") {
			baseURL = "http://" + baseURL
		}
		return baseURL, nil
	}
	host := strings.TrimSpace(request.Runtime.Host)
	if host == "" {
		host = strings.TrimSpace(request.Connection.Host)
	}
	if host == "" {
		return "", invalidParams("base_url is required")
	}
	scheme := strings.ToLower(configString(request.Connection.ExternalConfig, "scheme", "http"))
	if scheme != "http" && scheme != "https" {
		return "", invalidParams("scheme must be http or https")
	}
	port := request.Runtime.Port
	if port == 0 {
		port = request.Connection.Port
	}
	if port <= 0 {
		if scheme == "https" {
			port = 443
		} else {
			port = 80
		}
	}
	return scheme + "://" + host + ":" + strconv.Itoa(port), nil
}

func connectionUsername(request Request) string {
	if value := stringValue(request.Connection.Username); value != "" {
		return value
	}
	if value := configString(request.Connection.ExternalConfig, "username", ""); value != "" {
		return value
	}
	return secretValue(request, "username")
}

func connectionPassword(request Request) string {
	if value := stringValue(request.Connection.Password); value != "" {
		return value
	}
	if value := secretValue(request, "password"); value != "" {
		return value
	}
	return configString(request.Connection.ExternalConfig, "password", "")
}

func clampLimit(value, fallback, max int) int {
	if value <= 0 {
		return fallback
	}
	if value > max {
		return max
	}
	return value
}

func secretValue(request Request, keys ...string) string {
	for _, secrets := range []map[string]any{
		request.Connection.Secrets,
		request.Connection.ConnectionSecrets,
		request.Secrets,
	} {
		for _, key := range keys {
			if value := stringValue(secrets[key]); value != "" {
				return value
			}
		}
	}
	return ""
}

func configString(config map[string]any, key, fallback string) string {
	if config == nil {
		return fallback
	}
	if value := stringValue(config[key]); value != "" {
		return value
	}
	return fallback
}

func configInt(config map[string]any, key string, fallback int) int {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return fallback
}

func configBool(config map[string]any, key string, fallback bool) bool {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(value)
		if err == nil {
			return parsed
		}
	case float64:
		return value != 0
	}
	return fallback
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed), true
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func mapError(err error) *Error {
	var apiErr *dss.APIError
	if errors.As(err, &apiErr) {
		code := -32000
		if apiErr.Kind == dss.KindInvalidConfig {
			code = -32602
		}
		return &Error{Code: code, Kind: string(apiErr.Kind), Message: string(apiErr.Kind) + ": " + apiErr.Message}
	}
	if err == nil {
		return nil
	}
	return &Error{Code: -32000, Kind: "internal", Message: "internal: " + err.Error()}
}

func invalidParams(message string) *Error {
	return &Error{Code: -32602, Kind: "invalid_params", Message: "invalid_params: " + message}
}
