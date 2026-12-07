package dss

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testCredential = "test-credential"

type fakeDSS struct {
	loginCalls  atomic.Int32
	dataCalls   atomic.Int32
	failFirst   bool
	failedOnce  atomic.Bool
	lastQuery   atomic.Value // string
	lastBody    atomic.Value // map[string]any
	lastMethods atomic.Value // []string

	okStatusCalls   atomic.Int32
	failStatusCalls atomic.Int32
	jh555Calls      atomic.Int32
}

func (f *fakeDSS) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			defer r.Body.Close()
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body != nil {
				f.lastBody.Store(body)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/rest_j/v1/user/login" {
			f.loginCalls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "dss-session", Value: testCredential, Path: "/"})
			fmt.Fprint(w, `{"method":"login","status":0,"message":"ok","data":{"userName":"probe-user"}}`)
			return
		}
		if r.URL.Path == "/api/rest_j/v1/entrance/execute" && r.Method == http.MethodPost {
			f.dataCalls.Add(1)
			body, _ := f.lastBody.Load().(map[string]any)
			code, _ := body["executionCode"].(string)
			switch {
			case strings.Contains(code, "boom"):
				fmt.Fprint(w, `{"method":"exec","status":0,"message":"ok","data":{"taskID":556,"execID":"exec_probe_fail"}}`)
			case strings.Contains(code, "slow"):
				fmt.Fprint(w, `{"method":"exec","status":0,"message":"ok","data":{"taskID":557,"execID":"exec_probe_slow"}}`)
			case strings.Contains(code, "ghost"):
				fmt.Fprint(w, `{"method":"exec","status":0,"message":"ok","data":{"taskID":558,"execID":"exec_probe_ghost"}}`)
			default:
				fmt.Fprint(w, `{"method":"exec","status":0,"message":"ok","data":{"taskID":555,"execID":"exec_probe_ok"}}`)
			}
			return
		}
		f.dataCalls.Add(1)
		f.lastQuery.Store(r.URL.RawQuery)
		if f.failFirst && !f.failedOnce.Swap(true) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"method":"x","status":-1,"message":"not logged in"}`)
			return
		}
		if cookie, err := r.Cookie("dss-session"); err != nil || cookie.Value != testCredential {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"method":"x","status":-1,"message":"not logged in"}`)
			return
		}
		switch r.URL.Path {
		case "/api/rest_j/v1/dss/framework/workspace/workspaces":
			fmt.Fprint(w, `{"method":"ws","status":0,"message":"ok","data":{"workspaces":[{"id":7,"name":"probe_ws"}]}}`)
		case "/api/rest_j/v1/dss/framework/project/getAllProjects":
			body, _ := f.lastBody.Load().(map[string]any)
			if body["workspaceId"] != float64(7) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"method":"p","status":400,"message":"bad workspace"}`)
				return
			}
			fmt.Fprint(w, `{"method":"p","status":0,"message":"ok","data":{"projects":[{"id":101,"name":"probe_project"}]}}`)
		case "/api/rest_j/v1/datasource/dbs":
			fmt.Fprint(w, `{"method":"dbs","status":0,"message":"ok","data":{"dbs":[{"dbName":"probe_db"},{"dbName":"probe_db2"}]}}`)
		case "/api/rest_j/v1/datasource/tables":
			if r.URL.Query().Get("database") != "probe_db" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"method":"t","status":400,"message":"bad database"}`)
				return
			}
			fmt.Fprint(w, `{"method":"t","status":0,"message":"ok","data":{"tables":[{"tableName":"probe_table","isView":false,"createdBy":"probe"}]}}`)
		case "/api/rest_j/v1/datasource/getTableBaseInfo":
			if r.URL.Query().Get("tableName") != "probe_table" {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"method":"b","status":404,"message":"table not found"}`)
				return
			}
			fmt.Fprint(w, `{"method":"b","status":0,"message":"ok","data":{"tableBaseInfo":{"base":{"comment":"probe comment","partitionTable":true}}}}`)
		case "/api/rest_j/v1/datasource/getTableFieldsInfo":
			fmt.Fprint(w, `{"method":"f","status":0,"message":"ok","data":{"tableFieldsInfo":[{"name":"id","type":"bigint"},{"name":"dt","type":"string","partitionField":true}]}}`)
		case "/api/rest_j/v1/datasource/getTableStatisticInfo":
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"tableStatisticInfo":{"rowNum":100},"partitionList":[{"dt":"2024-01-01"}]}}`)
		case "/api/rest_j/v1/datasource/partitions":
			fmt.Fprint(w, `{"method":"pt","status":0,"message":"ok","data":{"isPartitionTable":true,"partitions":[{"dt":"2024-01-01"}]}}`)
		case "/api/rest_j/v1/datasource/all":
			fmt.Fprint(w, `{"method":"all","status":0,"message":"ok","data":{"dbs":[{"databaseName":"probe_db","tables":[{"tableName":"Probe_Table"}]},{"databaseName":"other_db","tables":[{"tableName":"probe_orders","isView":false}]}]}}`)
		case "/api/rest_j/v1/udf/all":
			fmt.Fprint(w, `{"method":"udf","status":0,"message":"ok","data":{"udfTree":[{"name":"probe_udf"}]}}`)
		case "/api/rest_j/v1/entrance/exec_probe_ok/status":
			if f.okStatusCalls.Add(1) == 1 {
				fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Running"}}`)
				return
			}
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Succeed"}}`)
		case "/api/rest_j/v1/entrance/exec_probe_fail/status":
			f.failStatusCalls.Add(1)
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Failed"}}`)
		case "/api/rest_j/v1/entrance/exec_probe_slow/status":
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Running"}}`)
		case "/api/rest_j/v1/entrance/exec_probe_ghost/status":
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Succeed"}}`)
		case "/api/rest_j/v1/jobhistory/list":
			switch r.URL.Query().Get("taskID") {
			case "555":
				if f.jh555Calls.Add(1) == 1 {
					// 首次查询任务尚未落库，触发一次重试。
					fmt.Fprint(w, `{"method":"jh","status":0,"message":"ok","data":{"tasks":[]}}`)
					return
				}
				fmt.Fprint(w, `{"method":"jh","status":0,"message":"ok","data":{"tasks":[{"taskID":555,"status":"Succeed","errCode":0,"errDesc":"","resultLocation":"hdfs://probe/result/555","engineType":"hive"}]}}`)
			case "556":
				fmt.Fprint(w, `{"method":"jh","status":0,"message":"ok","data":{"tasks":[{"taskID":556,"status":"Failed","errCode":22004,"errDesc":"用户 probe-user 在机器不存在","engineType":"hive"}]}}`)
			default:
				fmt.Fprint(w, `{"method":"jh","status":0,"message":"ok","data":{"tasks":[]}}`)
			}
		case "/api/rest_j/v1/filesystem/getDirFileTrees":
			fmt.Fprint(w, `{"method":"tree","status":0,"message":"ok","data":{"dirFileTrees":{"path":"hdfs://probe/result/555","children":[{"path":"hdfs://probe/result/555/_0","name":"_0"}]}}}`)
		case "/api/rest_j/v1/filesystem/openFile":
			fmt.Fprint(w, `{"method":"file","status":0,"message":"ok","data":{"metadata":["id","name"],"fileContent":[[1,"a"],[2,"b"]],"totalLine":2,"type":"table"}}`)
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"method":"x","status":403,"message":"permission denied"}`)
		}
	})
}

func newTestClient(t *testing.T, fake *fakeDSS, configure func(*Config)) *Client {
	t.Helper()
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	cfg := Config{
		BaseURL:  server.URL,
		Username: "probe-user",
		Password: "probe-password",
		Timeout:  5 * time.Second,
	}
	if configure != nil {
		configure(&cfg)
	}
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func TestNewClientValidatesConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"missing base url", Config{Username: "u", Password: "p"}},
		{"relative base url", Config{BaseURL: "/console", Username: "u", Password: "p"}},
		{"unsupported scheme", Config{BaseURL: "ftp://host", Username: "u", Password: "p"}},
		{"missing username", Config{BaseURL: "http://host", Password: "p"}},
		{"missing password", Config{BaseURL: "http://host", Username: "u"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewClient(tc.cfg); err == nil || !IsKind(err, KindInvalidConfig) {
				t.Fatalf("want invalid_config, got %v", err)
			}
		})
	}
}

func TestSessionCookieReusedAndUsernameCaptured(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		items, err := client.ListWorkspaces(ctx)
		if err != nil {
			t.Fatalf("ListWorkspaces: %v", err)
		}
		if len(items) != 1 || items[0]["name"] != "probe_ws" {
			t.Fatalf("unexpected workspaces: %#v", items)
		}
	}
	if got := fake.loginCalls.Load(); got != 1 {
		t.Fatalf("login calls = %d, want 1", got)
	}
	if client.UserName() != "probe-user" {
		t.Fatalf("username = %q", client.UserName())
	}
}

func TestSessionLossTriggersOneRelogin(t *testing.T) {
	fake := &fakeDSS{failFirst: true}
	client := newTestClient(t, fake, nil)
	items, err := client.ListWorkspaces(context.Background())
	if err != nil {
		t.Fatalf("ListWorkspaces after recovery: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("unexpected workspaces: %#v", items)
	}
	if got := fake.loginCalls.Load(); got != 2 {
		t.Fatalf("login calls = %d, want 2", got)
	}
}

func TestProjectsAndDatabases(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	projects, err := client.ListProjects(ctx, 7)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 1 || projects[0]["name"] != "probe_project" {
		t.Fatalf("unexpected projects: %#v", projects)
	}
	names, err := client.ListDatabases(ctx)
	if err != nil {
		t.Fatalf("ListDatabases: %v", err)
	}
	if strings.Join(names, ",") != "probe_db,probe_db2" {
		t.Fatalf("databases = %#v", names)
	}
}

func TestTablesAndSchema(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	tables, err := client.ListTables(ctx, "probe_db")
	if err != nil {
		t.Fatalf("ListTables: %v", err)
	}
	if len(tables) != 1 || tables[0]["tableName"] != "probe_table" {
		t.Fatalf("unexpected tables: %#v", tables)
	}
	schema, err := client.TableSchema(ctx, "probe_db", "probe_table")
	if err != nil {
		t.Fatalf("TableSchema: %v", err)
	}
	if schema["fieldCount"] != 2 {
		t.Fatalf("fieldCount = %#v", schema["fieldCount"])
	}
	fields, _ := schema["fields"].([]map[string]any)
	if len(fields) != 2 || fields[1]["partitionField"] != true {
		t.Fatalf("unexpected fields: %#v", fields)
	}
	if query := fake.lastQuery.Load().(string); !strings.Contains(query, "tableName=probe_table") {
		t.Fatalf("schema query = %q", query)
	}
}

func TestStatisticsAndPartitionsQueries(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	stats, err := client.TableStatistics(ctx, "probe_db", "probe_table", 20, 1, "desc")
	if err != nil {
		t.Fatalf("TableStatistics: %v", err)
	}
	if _, ok := stats["tableStatisticInfo"]; !ok {
		t.Fatalf("unexpected stats: %#v", stats)
	}
	query := fake.lastQuery.Load().(string)
	for _, part := range []string{"database=probe_db", "tableName=probe_table", "pageSize=20", "pageNow=1", "partitionSort=desc"} {
		if !strings.Contains(query, part) {
			t.Fatalf("stats query %q missing %q", query, part)
		}
	}
	info, err := client.ListPartitions(ctx, "probe_db", "probe_table")
	if err != nil {
		t.Fatalf("ListPartitions: %v", err)
	}
	if info["isPartitionTable"] != true {
		t.Fatalf("unexpected partitions: %#v", info)
	}
}

func TestSearchTablesFiltersCaseInsensitivelyAndLimits(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	results, err := client.SearchTables(ctx, "probe", 10)
	if err != nil {
		t.Fatalf("SearchTables: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %#v", results)
	}
	limited, err := client.SearchTables(ctx, "probe", 1)
	if err != nil {
		t.Fatalf("SearchTables limited: %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("limited = %#v", limited)
	}
}

func TestUDFsAndErrorKinds(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	ctx := context.Background()
	udfs, err := client.ListUDFs(ctx)
	if err != nil {
		t.Fatalf("ListUDFs: %v", err)
	}
	if _, ok := udfs["udfTree"]; !ok {
		t.Fatalf("unexpected udfs: %#v", udfs)
	}
	if _, err := client.ListTables(ctx, "missing_db"); err == nil || !IsKind(err, KindAPI) {
		t.Fatalf("want api error for bad database, got %v", err)
	}
	if err := client.request(ctx, http.MethodGet, "/api/rest_j/v1/unknown", nil, nil, nil); err == nil || !IsKind(err, KindForbidden) {
		t.Fatalf("want forbidden error, got %v", err)
	}
}

func TestRunSQLSuccessReadsResult(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	defer swapPollInterval(time.Millisecond)()
	result, err := client.RunSQL(context.Background(), "select * from probe", "hive", "hql", 5*time.Second, 100)
	if err != nil {
		t.Fatalf("RunSQL: %v", err)
	}
	if result["status"] != "Succeed" || result["taskID"] != int64(555) {
		t.Fatalf("unexpected result: %#v", result)
	}
	if result["resultPath"] != "hdfs://probe/result/555" {
		t.Fatalf("resultPath = %#v", result["resultPath"])
	}
	data, ok := result["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result data: %#v", result)
	}
	if data["path"] != "hdfs://probe/result/555/_0" || data["totalLine"] != 2 {
		t.Fatalf("unexpected result data: %#v", data)
	}
	if _, ok := data["headRows"].([]any); !ok {
		t.Fatalf("headRows = %#v", data["headRows"])
	}
	if body, ok := data["bodyRows"].([]any); !ok || len(body) != 2 {
		t.Fatalf("bodyRows = %#v", data["bodyRows"])
	}
	if fake.okStatusCalls.Load() < 2 {
		t.Fatalf("status polls = %d, want >= 2 (Running then Succeed)", fake.okStatusCalls.Load())
	}
	if fake.jh555Calls.Load() < 2 {
		t.Fatalf("jobhistory calls = %d, want >= 2 (retry after empty first page)", fake.jh555Calls.Load())
	}
	body, _ := fake.lastBody.Load().(map[string]any)
	if body["executeApplicationName"] != "hive" || body["runType"] != "hql" || body["executionCode"] != "select * from probe" {
		t.Fatalf("unexpected execute payload: %#v", body)
	}
}

func TestRunSQLFailedTaskReportsPlatformError(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	defer swapPollInterval(time.Millisecond)()
	result, err := client.RunSQL(context.Background(), "select boom", "hive", "hql", 5*time.Second, 100)
	if err != nil {
		t.Fatalf("RunSQL: %v", err)
	}
	if result["status"] != "Failed" || result["errCode"] != 22004 {
		t.Fatalf("unexpected failed result: %#v", result)
	}
	if !strings.Contains(result["errDesc"].(string), "在机器不存在") {
		t.Fatalf("errDesc = %#v", result["errDesc"])
	}
	if _, hasResult := result["result"]; hasResult {
		t.Fatalf("failed job should not read result: %#v", result)
	}
}

func TestRunSQLTimeoutKeepsRunningStatus(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	defer swapPollInterval(10 * time.Millisecond)()
	result, err := client.RunSQL(context.Background(), "select slow", "hive", "hql", 30*time.Millisecond, 100)
	if err != nil {
		t.Fatalf("RunSQL: %v", err)
	}
	if result["timedOut"] != true || result["status"] != "Running" {
		t.Fatalf("unexpected timeout result: %#v", result)
	}
	if _, hasResult := result["result"]; hasResult {
		t.Fatalf("timed out job should not read result: %#v", result)
	}
}

func TestRunSQLWarnsWhenJobRecordMissing(t *testing.T) {
	fake := &fakeDSS{}
	client := newTestClient(t, fake, nil)
	defer swapPollInterval(time.Millisecond)()
	result, err := client.RunSQL(context.Background(), "select ghost", "hive", "hql", 5*time.Second, 100)
	if err != nil {
		t.Fatalf("RunSQL: %v", err)
	}
	if result["status"] != "Succeed" {
		t.Fatalf("status = %#v", result["status"])
	}
	if _, ok := result["taskWarning"].(string); !ok {
		t.Fatalf("missing taskWarning: %#v", result)
	}
	if _, hasResult := result["result"]; hasResult {
		t.Fatalf("no task record means no result read: %#v", result)
	}
}

func swapPollInterval(interval time.Duration) func() {
	previous := executionPollInterval
	executionPollInterval = interval
	return func() { executionPollInterval = previous }
}

func TestKindForMessage(t *testing.T) {
	cases := map[string]Kind{
		"用户未登录":             KindAuth,
		"permission denied": KindForbidden,
		"table not found":   KindNotFound,
		"something else":    KindAPI,
	}
	for message, want := range cases {
		if got := kindForMessage(message); got != want {
			t.Fatalf("kindForMessage(%q) = %q, want %q", message, got, want)
		}
	}
}
