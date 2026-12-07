package dss

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind 是 DSS 客户端错误的分类，RPC 层据此保留可读的错误前缀。
type Kind string

const (
	KindInvalidConfig Kind = "invalid_config"
	KindAuth          Kind = "auth"
	KindForbidden     Kind = "forbidden"
	KindNotFound      Kind = "not_found"
	KindAPI           Kind = "api"
	KindNetwork       Kind = "network"
)

// APIError 携带 DSS 返回的状态码与错误描述。
type APIError struct {
	Kind    Kind
	Message string
	Status  int
}

func (e *APIError) Error() string { return e.Message }

func IsKind(err error, kind Kind) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Kind == kind
}

func apiError(kind Kind, format string, args ...any) *APIError {
	return &APIError{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Config 是连接 DSS 的全部参数。
type Config struct {
	BaseURL            string
	Username           string
	Password           string
	Timeout            time.Duration
	InsecureSkipVerify bool
}

// Client 是 DSS 管理台客户端：会话 Cookie 保存在 http.Client 的 cookie jar 中，
// 会话失效时自动重登一次。
type Client struct {
	cfg  Config
	base string
	http *http.Client

	mu       sync.Mutex
	loggedIn bool
	username string
	loginMu  sync.Mutex
}

const maxBodyBytes = 32 << 20

func NewClient(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, apiError(KindInvalidConfig, "base_url is required")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, apiError(KindInvalidConfig, "base_url must be an absolute http(s) URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, apiError(KindInvalidConfig, "base_url must use http or https")
	}
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.Username == "" {
		return nil, apiError(KindInvalidConfig, "缺少用户名：DSS 账号")
	}
	if cfg.Password == "" {
		return nil, apiError(KindInvalidConfig, "缺少密码：DSS 账号")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, apiError(KindInvalidConfig, "初始化 Cookie 存储失败：%v", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // 连接配置显式允许内网自签证书
	return &Client{
		cfg:  cfg,
		base: base,
		http: &http.Client{Transport: transport, Timeout: cfg.Timeout, Jar: jar},
	}, nil
}

func (c *Client) BaseURL() string { return c.base }

// UserName 返回登录会话中的用户名（登录成功后可用）。
func (c *Client) UserName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.username
}

// CloseIdleConnections 释放连接池；连接断开或重建时调用。
func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// ---------- 登录与会话 ----------

type envelope struct {
	Method  string          `json:"method"`
	Status  int             `json:"status"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// login 使用管理台账号登录，服务端通过 Set-Cookie 建立会话。
func (c *Client) login(ctx context.Context) error {
	payload := map[string]string{
		"userName": c.cfg.Username,
		"password": c.cfg.Password,
	}
	data, status, err := c.send(ctx, http.MethodPost, "/api/rest_j/v1/user/login", nil, payload)
	if err != nil {
		return err
	}
	env, parseErr := parseEnvelope(data)
	if parseErr != nil {
		return apiError(KindAuth, "DSS 登录响应无法解析（HTTP %d）：%s", status, snippet(data))
	}
	if status < 200 || status >= 300 {
		return apiError(KindAuth, "DSS 登录失败（HTTP %d）：%s", status, firstNonEmpty(env.Message, snippet(data)))
	}
	if env.Status != 0 {
		return apiError(KindAuth, "DSS 登录失败：%s", firstNonEmpty(env.Message, snippet(data)))
	}
	var info struct {
		UserName string `json:"userName"`
	}
	_ = json.Unmarshal(env.Data, &info)
	c.mu.Lock()
	c.loggedIn = true
	c.username = info.UserName
	c.mu.Unlock()
	return nil
}

// EnsureSession 保证当前客户端已登录。
func (c *Client) EnsureSession(ctx context.Context) error {
	c.mu.Lock()
	loggedIn := c.loggedIn
	c.mu.Unlock()
	if loggedIn {
		return nil
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	loggedIn = c.loggedIn
	c.mu.Unlock()
	if loggedIn {
		return nil
	}
	return c.login(ctx)
}

func (c *Client) sessionExpired() {
	c.mu.Lock()
	c.loggedIn = false
	c.mu.Unlock()
}

// send 发起一次底层 HTTP 请求，不处理会话。
func (c *Client) send(ctx context.Context, method, path string, query url.Values, body any) ([]byte, int, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, 0, apiError(KindInvalidConfig, "请求体无法序列化：%v", err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, 0, apiError(KindInvalidConfig, "请求地址无效：%v", err)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, apiError(KindNetwork, "无法连接 DSS：%v", err)
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if readErr != nil {
		return nil, resp.StatusCode, apiError(KindNetwork, "读取 DSS 响应失败：%v", readErr)
	}
	return data, resp.StatusCode, nil
}

func parseEnvelope(data []byte) (*envelope, error) {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	return &env, nil
}

func sessionLost(status int, env *envelope, data []byte) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if env != nil && env.Status == -1 {
		return true
	}
	text := strings.ToLower(string(data))
	return strings.Contains(text, "not logged in") ||
		strings.Contains(text, "尚未登录") ||
		strings.Contains(text, "请先登录")
}

// request 执行一次带会话的请求，并把 envelope.data 解码到 out。
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	if err := c.EnsureSession(ctx); err != nil {
		return err
	}
	data, status, err := c.send(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	env, parseErr := parseEnvelope(data)
	if parseErr != nil {
		if status < 200 || status >= 300 {
			return errorFromResponse(status, data)
		}
		return apiError(KindAPI, "DSS 响应无法解析：%s", snippet(data))
	}
	if sessionLost(status, env, data) {
		c.sessionExpired()
		if loginErr := c.login(ctx); loginErr != nil {
			return loginErr
		}
		data, status, err = c.send(ctx, method, path, query, body)
		if err != nil {
			return err
		}
		env, parseErr = parseEnvelope(data)
		if parseErr != nil {
			return apiError(KindAPI, "DSS 响应无法解析：%s", snippet(data))
		}
		if sessionLost(status, env, data) {
			return apiError(KindAuth, "DSS 会话已失效，重登后仍被拒绝，请检查账号权限")
		}
	}
	if status < 200 || status >= 300 {
		return errorFromResponse(status, data)
	}
	if env.Status != 0 {
		return apiError(kindForMessage(env.Message), "DSS 返回错误：%s", firstNonEmpty(env.Message, snippet(data)))
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return apiError(KindAPI, "DSS 响应数据无法解析：%v", err)
		}
	}
	return nil
}

func kindForMessage(message string) Kind {
	text := strings.ToLower(message)
	switch {
	case strings.Contains(text, "not logged in"), strings.Contains(text, "登录"):
		return KindAuth
	case strings.Contains(text, "permission"), strings.Contains(text, "权限"), strings.Contains(text, "forbidden"):
		return KindForbidden
	case strings.Contains(text, "not found"), strings.Contains(text, "不存在"):
		return KindNotFound
	default:
		return KindAPI
	}
}

func errorFromResponse(status int, data []byte) error {
	detail := responseDetail(data)
	if detail == "" {
		detail = http.StatusText(status)
	}
	switch status {
	case http.StatusUnauthorized:
		return &APIError{Kind: KindAuth, Message: "DSS 认证失败：" + detail, Status: status}
	case http.StatusForbidden:
		return &APIError{Kind: KindForbidden, Message: "DSS 拒绝访问：" + detail, Status: status}
	case http.StatusNotFound:
		return &APIError{Kind: KindNotFound, Message: "DSS 资源不存在：" + detail, Status: status}
	default:
		return &APIError{Kind: KindAPI, Message: fmt.Sprintf("DSS 返回 HTTP %d：%s", status, detail), Status: status}
	}
}

func responseDetail(data []byte) string {
	var env envelope
	if json.Unmarshal(data, &env) == nil && strings.TrimSpace(env.Message) != "" {
		return truncate(strings.TrimSpace(env.Message), 500)
	}
	return truncate(strings.TrimSpace(string(data)), 500)
}

func snippet(data []byte) string { return truncate(strings.TrimSpace(string(data)), 300) }

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// ---------- 查询方法 ----------

// ListWorkspaces 返回当前账号可见的工作空间。
func (c *Client) ListWorkspaces(ctx context.Context) ([]map[string]any, error) {
	var data struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/dss/framework/workspace/workspaces", nil, nil, &data); err != nil {
		return nil, err
	}
	if data.Workspaces == nil {
		data.Workspaces = []map[string]any{}
	}
	return data.Workspaces, nil
}

// ListProjects 返回指定工作空间内的项目。
func (c *Client) ListProjects(ctx context.Context, workspaceID int) ([]map[string]any, error) {
	body := map[string]any{"workspaceId": workspaceID}
	var data struct {
		Projects []map[string]any `json:"projects"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/rest_j/v1/dss/framework/project/getAllProjects", nil, body, &data); err != nil {
		return nil, err
	}
	if data.Projects == nil {
		data.Projects = []map[string]any{}
	}
	return data.Projects, nil
}

// ListDatabases 返回 Hive 数据库名。
func (c *Client) ListDatabases(ctx context.Context) ([]string, error) {
	var data struct {
		DBs []struct {
			DBName string `json:"dbName"`
		} `json:"dbs"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/dbs", nil, nil, &data); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(data.DBs))
	for _, item := range data.DBs {
		if strings.TrimSpace(item.DBName) != "" {
			names = append(names, item.DBName)
		}
	}
	return names, nil
}

// ListTables 返回指定数据库的表。
func (c *Client) ListTables(ctx context.Context, database string) ([]map[string]any, error) {
	query := url.Values{}
	query.Set("database", database)
	var data struct {
		Tables []map[string]any `json:"tables"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/tables", query, nil, &data); err != nil {
		return nil, err
	}
	if data.Tables == nil {
		data.Tables = []map[string]any{}
	}
	return data.Tables, nil
}

// ListColumns 返回指定表的列（字段名/类型/分区标记）。
func (c *Client) ListColumns(ctx context.Context, database, table string) ([]map[string]any, error) {
	query := url.Values{}
	query.Set("database", database)
	query.Set("table", table)
	var data struct {
		Columns []map[string]any `json:"columns"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/columns", query, nil, &data); err != nil {
		return nil, err
	}
	if data.Columns == nil {
		data.Columns = []map[string]any{}
	}
	return data.Columns, nil
}

// TableSchema 聚合表基础信息与字段定义。
func (c *Client) TableSchema(ctx context.Context, database, table string) (map[string]any, error) {
	query := url.Values{}
	query.Set("database", database)
	query.Set("tableName", table)
	var base struct {
		TableBaseInfo map[string]any `json:"tableBaseInfo"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/getTableBaseInfo", query, nil, &base); err != nil {
		return nil, err
	}
	var fields struct {
		TableFieldsInfo []map[string]any `json:"tableFieldsInfo"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/getTableFieldsInfo", query, nil, &fields); err != nil {
		return nil, err
	}
	if fields.TableFieldsInfo == nil {
		fields.TableFieldsInfo = []map[string]any{}
	}
	return map[string]any{
		"database":   database,
		"table":      table,
		"baseInfo":   base.TableBaseInfo,
		"fields":     fields.TableFieldsInfo,
		"fieldCount": len(fields.TableFieldsInfo),
	}, nil
}

// TableStatistics 返回表统计信息与分区摘要。
func (c *Client) TableStatistics(ctx context.Context, database, table string, pageSize, pageNow int, partitionSort string) (map[string]any, error) {
	query := url.Values{}
	query.Set("database", database)
	query.Set("tableName", table)
	query.Set("pageSize", fmt.Sprintf("%d", pageSize))
	query.Set("pageNow", fmt.Sprintf("%d", pageNow))
	if strings.TrimSpace(partitionSort) != "" {
		query.Set("partitionSort", partitionSort)
	}
	var data map[string]any
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/getTableStatisticInfo", query, nil, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// ListPartitions 返回表的分区信息。
func (c *Client) ListPartitions(ctx context.Context, database, table string) (map[string]any, error) {
	query := url.Values{}
	query.Set("database", database)
	query.Set("table", table)
	var data map[string]any
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/partitions", query, nil, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// SearchTables 在完整库表清单中按关键字过滤（库名或表名，忽略大小写）。
func (c *Client) SearchTables(ctx context.Context, keyword string, limit int) ([]map[string]any, error) {
	var data struct {
		DBs []struct {
			DatabaseName string `json:"databaseName"`
			Tables       []struct {
				TableName    string `json:"tableName"`
				IsView       bool   `json:"isView"`
				DatabaseName string `json:"databaseName"`
				CreatedBy    string `json:"createdBy"`
				CreatedAt    int64  `json:"createdAt"`
				LastAccessAt int64  `json:"lastAccessAt"`
			} `json:"tables"`
		} `json:"dbs"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/datasource/all", nil, nil, &data); err != nil {
		return nil, err
	}
	needle := strings.ToLower(strings.TrimSpace(keyword))
	results := make([]map[string]any, 0, limit)
	for _, db := range data.DBs {
		database := db.DatabaseName
		for _, table := range db.Tables {
			if needle != "" &&
				!strings.Contains(strings.ToLower(database), needle) &&
				!strings.Contains(strings.ToLower(table.TableName), needle) {
				continue
			}
			results = append(results, map[string]any{
				"database":     database,
				"table":        table.TableName,
				"isView":       table.IsView,
				"createdBy":    table.CreatedBy,
				"createdAt":    table.CreatedAt,
				"lastAccessAt": table.LastAccessAt,
			})
			if len(results) >= limit {
				return results, nil
			}
		}
	}
	return results, nil
}

// ListUDFs 返回当前账号可见的 UDF 树。
func (c *Client) ListUDFs(ctx context.Context) (map[string]any, error) {
	var data map[string]any
	if err := c.request(ctx, http.MethodPost, "/api/rest_j/v1/udf/all", nil, map[string]any{}, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// ---------- 执行（Linkis） ----------

// executionPollInterval 是任务状态轮询间隔；测试可覆盖。
var executionPollInterval = 2 * time.Second

const (
	execStatusSucceed = "Succeed"
	execStatusFailed  = "Failed"
)

func execTerminal(status string) bool {
	switch status {
	case "Succeed", "Failed", "Cancelled", "Timeout":
		return true
	}
	return false
}

// RunSQL 通过 Linkis 提交单条 SQL，等待终态并返回状态与错误信息；
// 成功时尽力读取结果首页数据（读取失败会以 resultError 字段说明）。
func (c *Client) RunSQL(ctx context.Context, sqlText, engine, runType string, maxWait time.Duration, resultPageSize int) (map[string]any, error) {
	body := map[string]any{
		"executeApplicationName": engine,
		"executionCode":          sqlText,
		"runType":                runType,
		"postType":               "http",
		"params": map[string]any{
			"variable": map[string]any{},
			"configuration": map[string]any{
				"special": map[string]any{},
				"runtime": map[string]any{"args": "", "env": []any{}},
				"startup": map[string]any{},
			},
		},
		"source": map[string]any{"scriptPath": "dbx_query.sql"},
	}
	var submit struct {
		TaskID int64  `json:"taskID"`
		ExecID string `json:"execID"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/rest_j/v1/entrance/execute", nil, body, &submit); err != nil {
		return nil, err
	}
	started := time.Now()
	status := "Running"
	result := map[string]any{
		"status":  status,
		"taskID":  submit.TaskID,
		"execID":  submit.ExecID,
		"engine":  engine,
		"runType": runType,
	}
	deadline := started.Add(maxWait)
	for {
		var current struct {
			Status string `json:"status"`
		}
		if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/entrance/"+url.PathEscape(submit.ExecID)+"/status", nil, nil, &current); err != nil {
			return nil, err
		}
		if value := strings.TrimSpace(current.Status); value != "" {
			status = value
			result["status"] = status
		}
		if execTerminal(status) {
			break
		}
		if time.Now().After(deadline) {
			result["timedOut"] = true
			result["elapsedSeconds"] = int(time.Since(started).Seconds())
			return result, nil
		}
		wait := executionPollInterval
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		time.Sleep(wait)
	}
	result["elapsedSeconds"] = int(time.Since(started).Seconds())

	task, taskErr := c.jobTask(ctx, submit.TaskID)
	if taskErr == nil && task == nil {
		// 状态已终态但任务历史可能尚未落库，短暂等待后重试一次。
		time.Sleep(executionPollInterval)
		task, taskErr = c.jobTask(ctx, submit.TaskID)
	}
	if taskErr != nil {
		result["taskError"] = taskErr.Error()
		return result, nil
	}
	if task == nil {
		result["taskWarning"] = "任务历史中暂未找到该任务记录，状态取自轮询接口"
	}
	if task != nil {
		result["status"] = task.Status
		if task.Status == execStatusFailed || task.ErrCode != 0 {
			result["errCode"] = task.ErrCode
			result["errDesc"] = task.ErrDesc
		}
		if task.ResultLocation != "" {
			result["resultPath"] = task.ResultLocation
		}
	}
	if result["status"] == execStatusSucceed && task != nil && task.ResultLocation != "" {
		data, readErr := c.readResult(ctx, task.ResultLocation, resultPageSize)
		if readErr != nil {
			result["resultError"] = readErr.Error()
		} else {
			result["result"] = data
		}
	}
	return result, nil
}

type jobTask struct {
	TaskID         int64  `json:"taskID"`
	Status         string `json:"status"`
	ErrCode        int    `json:"errCode"`
	ErrDesc        string `json:"errDesc"`
	ResultLocation string `json:"resultLocation"`
	EngineType     string `json:"engineType"`
}

// jobTask 查询任务历史中的单条任务记录。
func (c *Client) jobTask(ctx context.Context, taskID int64) (*jobTask, error) {
	query := url.Values{}
	query.Set("taskID", strconv.FormatInt(taskID, 10))
	query.Set("pageSize", "5")
	query.Set("pageNow", "1")
	var history struct {
		Tasks []jobTask `json:"tasks"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/jobhistory/list", query, nil, &history); err != nil {
		return nil, err
	}
	for i := range history.Tasks {
		if history.Tasks[i].TaskID == taskID {
			return &history.Tasks[i], nil
		}
	}
	return nil, nil
}

// readResult 从结果目录读取首页数据（与 DSS 前端同款链路：getDirFileTrees → openFile）。
func (c *Client) readResult(ctx context.Context, location string, pageSize int) (map[string]any, error) {
	path := location
	treeQuery := url.Values{}
	treeQuery.Set("path", location)
	var tree struct {
		DirFileTrees struct {
			Children []struct {
				Path string `json:"path"`
			} `json:"children"`
		} `json:"dirFileTrees"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/filesystem/getDirFileTrees", treeQuery, nil, &tree); err == nil {
		for _, child := range tree.DirFileTrees.Children {
			if strings.TrimSpace(child.Path) != "" {
				path = child.Path
				break
			}
		}
	}
	fileQuery := url.Values{}
	fileQuery.Set("path", path)
	fileQuery.Set("page", "1")
	fileQuery.Set("pageSize", strconv.Itoa(pageSize))
	var file struct {
		Metadata    []any  `json:"metadata"`
		FileContent []any  `json:"fileContent"`
		TotalLine   int    `json:"totalLine"`
		Type        string `json:"type"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/rest_j/v1/filesystem/openFile", fileQuery, nil, &file); err != nil {
		return nil, err
	}
	return map[string]any{
		"path":      path,
		"type":      file.Type,
		"headRows":  file.Metadata,
		"bodyRows":  file.FileContent,
		"totalLine": file.TotalLine,
	}, nil
}
