package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const rpcTestCredential = "rpc-test-cookie"

func fakeDSSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/rest_j/v1/user/login" {
			http.SetCookie(w, &http.Cookie{Name: "dss-session", Value: rpcTestCredential, Path: "/"})
			fmt.Fprint(w, `{"method":"login","status":0,"message":"ok","data":{"userName":"probe-user"}}`)
			return
		}
		cookie, err := r.Cookie("dss-session")
		if err != nil || cookie.Value != rpcTestCredential {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"method":"x","status":-1,"message":"not logged in"}`)
			return
		}
		switch r.URL.Path {
		case "/api/rest_j/v1/dss/framework/workspace/workspaces":
			fmt.Fprint(w, `{"method":"ws","status":0,"message":"ok","data":{"workspaces":[{"id":7,"name":"probe_ws"}]}}`)
		case "/api/rest_j/v1/datasource/dbs":
			fmt.Fprint(w, `{"method":"dbs","status":0,"message":"ok","data":{"dbs":[{"dbName":"probe_db"}]}}`)
		case "/api/rest_j/v1/datasource/getTableBaseInfo":
			fmt.Fprint(w, `{"method":"b","status":0,"message":"ok","data":{"tableBaseInfo":{"base":{"comment":"probe comment"}}}}`)
		case "/api/rest_j/v1/datasource/getTableFieldsInfo":
			fmt.Fprint(w, `{"method":"f","status":0,"message":"ok","data":{"tableFieldsInfo":[{"name":"id","type":"bigint"}]}}`)
		default:
			fmt.Fprint(w, `{"method":"x","status":0,"message":"ok","data":{}}`)
		}
	})
}

func newServiceWithServer(t *testing.T) (*Service, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(fakeDSSHandler())
	t.Cleanup(server.Close)
	return NewService(), server
}

func rawRequest(t *testing.T, request Request) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return data
}

func connectionRequest(baseURL string) Request {
	var request Request
	request.ConnectionID = "conn-probe"
	request.Connection.ID = "conn-probe"
	request.Connection.Username = "probe-user"
	request.Connection.Password = "probe-password"
	request.Connection.ExternalConfig = map[string]any{"base_url": baseURL}
	request.Runtime.Host = "127.0.0.1"
	request.Runtime.Port = 9000
	return request
}

func TestHandleLifecycleAndMcp(t *testing.T) {
	service, server := newServiceWithServer(t)
	ctx := context.Background()
	connect := connectionRequest(server.URL)

	test, rpcErr := service.Handle(ctx, "connection/test", rawRequest(t, connect))
	if rpcErr != nil {
		t.Fatalf("connection/test: %v", rpcErr)
	}
	result := test.(map[string]any)
	if result["success"] != true || result["workspaceCount"] != 1 {
		t.Fatalf("unexpected test result: %#v", result)
	}

	if _, rpcErr = service.Handle(ctx, "connection/connect", rawRequest(t, connect)); rpcErr != nil {
		t.Fatalf("connection/connect: %v", rpcErr)
	}

	databases, rpcErr := service.Handle(ctx, "dss/databases", rawRequest(t, Request{ConnectionID: "conn-probe"}))
	if rpcErr != nil {
		t.Fatalf("dss/databases: %v", rpcErr)
	}
	if got := databases.(map[string]any)["databases"].([]string); len(got) != 1 || got[0] != "probe_db" {
		t.Fatalf("unexpected databases: %#v", got)
	}

	tools, rpcErr := service.Handle(ctx, "mcp/tools", nil)
	if rpcErr != nil {
		t.Fatalf("mcp/tools: %v", rpcErr)
	}
	toolList := tools.(map[string]any)["tools"].([]map[string]any)
	if len(toolList) != 10 {
		t.Fatalf("tool count = %d, want 10", len(toolList))
	}
	for _, tool := range toolList {
		if tool["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatalf("tool %v is not read-only", tool["name"])
		}
	}

	call := Request{
		Tool:      "get_table_schema",
		Arguments: json.RawMessage(`{"database":"probe_db","table":"probe_table"}`),
		Lifecycle: rawRequest(t, connect),
	}
	reply, rpcErr := service.Handle(ctx, "mcp/call", rawRequest(t, call))
	if rpcErr != nil {
		t.Fatalf("mcp/call: %v", rpcErr)
	}
	text := reply.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, `"fieldCount":1`) || !strings.Contains(text, "probe comment") {
		t.Fatalf("unexpected schema text: %s", text)
	}

	unknown := Request{Tool: "drop_all", Lifecycle: rawRequest(t, connect)}
	reply, rpcErr = service.Handle(ctx, "mcp/call", rawRequest(t, unknown))
	if rpcErr != nil {
		t.Fatalf("unknown tool rpc error: %v", rpcErr)
	}
	if reply.(map[string]any)["isError"] != true {
		t.Fatalf("unknown tool should be an error result: %#v", reply)
	}

	missing := Request{Tool: "list_tables", Arguments: json.RawMessage(`{}`), Lifecycle: rawRequest(t, connect)}
	reply, rpcErr = service.Handle(ctx, "mcp/call", rawRequest(t, missing))
	if rpcErr != nil {
		t.Fatalf("missing database rpc error: %v", rpcErr)
	}
	text = reply.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "database is required") {
		t.Fatalf("unexpected missing database text: %s", text)
	}

	if _, rpcErr = service.Handle(ctx, "connection/disconnect", rawRequest(t, Request{ConnectionID: "conn-probe"})); rpcErr != nil {
		t.Fatalf("connection/disconnect: %v", rpcErr)
	}
	if _, rpcErr = service.Handle(ctx, "dss/databases", rawRequest(t, Request{ConnectionID: "conn-probe"})); rpcErr == nil || rpcErr.Kind != "not_connected" {
		t.Fatalf("want not_connected after disconnect, got %v", rpcErr)
	}
}

func TestHandleErrors(t *testing.T) {
	service := NewService()
	ctx := context.Background()
	if _, rpcErr := service.Handle(ctx, "mcp/call", json.RawMessage(`{bad json`)); rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("want invalid params, got %v", rpcErr)
	}
	if _, rpcErr := service.Handle(ctx, "unknown/method", nil); rpcErr == nil || rpcErr.Code != -32601 {
		t.Fatalf("want method not found, got %v", rpcErr)
	}
	if _, rpcErr := service.Handle(ctx, "dss/databases", nil); rpcErr == nil || rpcErr.Kind != "not_connected" {
		t.Fatalf("want not_connected, got %v", rpcErr)
	}
	connect := connectionRequest("http://127.0.0.1:1")
	service2, _ := newServiceWithServer(t)
	connect.Connection.Password = "bad-password"
	if _, rpcErr := service2.Handle(ctx, "connection/test", rawRequest(t, connect)); rpcErr == nil || rpcErr.Kind != "network" {
		t.Fatalf("want network error, got %v", rpcErr)
	}
}

func TestResolveEndpoint(t *testing.T) {
	request := connectionRequest("dss.internal:8085")
	endpoint, rpcErr := resolveEndpoint(request)
	if rpcErr != nil || endpoint != "http://dss.internal:8085" {
		t.Fatalf("endpoint = %q, err = %v", endpoint, rpcErr)
	}

	request.Connection.ExternalConfig = map[string]any{"scheme": "https"}
	request.Connection.Host = "dss.internal"
	request.Connection.Port = 8443
	request.Runtime.Host = ""
	request.Runtime.Port = 0
	endpoint, rpcErr = resolveEndpoint(request)
	if rpcErr != nil || endpoint != "https://dss.internal:8443" {
		t.Fatalf("endpoint = %q, err = %v", endpoint, rpcErr)
	}

	request.Connection.ExternalConfig = map[string]any{"scheme": "ftp"}
	if _, rpcErr = resolveEndpoint(request); rpcErr == nil {
		t.Fatal("want scheme validation error")
	}

	empty := Request{}
	if _, rpcErr = resolveEndpoint(empty); rpcErr == nil || rpcErr.Kind != "invalid_params" {
		t.Fatalf("want invalid_params, got %v", rpcErr)
	}
}

func TestExecuteSQLGuardAndResult(t *testing.T) {
	var executeCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/rest_j/v1/user/login" {
			http.SetCookie(w, &http.Cookie{Name: "dss-session", Value: rpcTestCredential, Path: "/"})
			fmt.Fprint(w, `{"method":"login","status":0,"message":"ok","data":{"userName":"probe-user"}}`)
			return
		}
		cookie, err := r.Cookie("dss-session")
		if err != nil || cookie.Value != rpcTestCredential {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"method":"x","status":-1,"message":"not logged in"}`)
			return
		}
		switch r.URL.Path {
		case "/api/rest_j/v1/entrance/execute":
			executeCalls.Add(1)
			fmt.Fprint(w, `{"method":"exec","status":0,"message":"ok","data":{"taskID":555,"execID":"exec_1"}}`)
		case "/api/rest_j/v1/entrance/exec_1/status":
			fmt.Fprint(w, `{"method":"s","status":0,"message":"ok","data":{"status":"Succeed"}}`)
		case "/api/rest_j/v1/jobhistory/list":
			fmt.Fprint(w, `{"method":"jh","status":0,"message":"ok","data":{"tasks":[{"taskID":555,"status":"Succeed","resultLocation":"hdfs://probe/555"}]}}`)
		case "/api/rest_j/v1/filesystem/getDirFileTrees":
			fmt.Fprint(w, `{"method":"t","status":0,"message":"ok","data":{"dirFileTrees":{"children":[{"path":"hdfs://probe/555/_0"}]}}}`)
		case "/api/rest_j/v1/filesystem/openFile":
			fmt.Fprint(w, `{"method":"f","status":0,"message":"ok","data":{"metadata":["id"],"fileContent":[[1]],"totalLine":1}}`)
		default:
			fmt.Fprint(w, `{"method":"x","status":0,"message":"ok","data":{}}`)
		}
	}))
	t.Cleanup(server.Close)

	service := NewService()
	connect := connectionRequest(server.URL)
	ctx := context.Background()
	if _, rpcErr := service.Handle(ctx, "connection/connect", rawRequest(t, connect)); rpcErr != nil {
		t.Fatalf("connect: %v", rpcErr)
	}
	call := func(arguments string) (map[string]any, string) {
		t.Helper()
		request := Request{Tool: "execute_sql", Arguments: json.RawMessage(arguments), Lifecycle: rawRequest(t, connect)}
		reply, rpcErr := service.Handle(ctx, "mcp/call", rawRequest(t, request))
		if rpcErr != nil {
			t.Fatalf("execute_sql rpc error: %v", rpcErr)
		}
		result := reply.(map[string]any)
		return result, result["content"].([]map[string]any)[0]["text"].(string)
	}

	if _, text := call(`{}`); !strings.Contains(text, "sql is required") {
		t.Fatalf("missing sql text = %s", text)
	}
	if _, text := call(`{"sql":"use probe_db; drop table probe_table"}`); !strings.Contains(text, "仅允许只读语句") {
		t.Fatalf("guard text = %s", text)
	}
	if _, text := call(`{"sql":"with x as (select 1) insert into t select * from x"}`); !strings.Contains(text, "仅允许只读语句") {
		t.Fatalf("with-insert guard text = %s", text)
	}
	if _, text := call(`{"sql":"select 1","engine":"python"}`); !strings.Contains(text, "仅支持 SQL 引擎") {
		t.Fatalf("engine guard text = %s", text)
	}
	if _, text := call(`{"sql":"select 1","engine":"shell"}`); !strings.Contains(text, "仅支持 SQL 引擎") {
		t.Fatalf("shell engine guard text = %s", text)
	}
	if got := executeCalls.Load(); got != 0 {
		t.Fatalf("rejected sql reached upstream %d times", got)
	}

	_, text := call(`{"sql":"select * from probe_table limit 1"}`)
	for _, part := range []string{`"status":"Succeed"`, `"headRows"`, "hdfs://probe/555/_0", `"taskID":555`} {
		if !strings.Contains(text, part) {
			t.Fatalf("execute result %q missing %q", text, part)
		}
	}
	if got := executeCalls.Load(); got != 1 {
		t.Fatalf("execute calls = %d, want 1", got)
	}
}

func TestReadOnlySQLGuard(t *testing.T) {
	allowed := []string{
		"select 1",
		"SELECT * FROM t",
		"  show tables",
		"desc db.t",
		"describe db.t",
		"-- note\nselect 1",
		"with x as (select 1) select * from x",
		"use db; select 1",
		"explain select 1",
		"(select 1)",
		// 字符串字面量里的写关键字不算写语句。
		"select * from t where name = 'update'",
		"select \"drop\" as word",
		// SHOW CREATE TABLE 是只读元数据查询。
		"show create table t",
	}
	for _, sqlText := range allowed {
		if !readOnlySQL(sqlText) {
			t.Fatalf("readOnlySQL(%q) = false, want true", sqlText)
		}
	}
	rejected := []string{
		"",
		"drop table t",
		"insert into t values (1)",
		"update t set a = 1",
		"use db; drop table t",
		"select 1; delete from t",
		"/* c */ select 1",
		"truncate table t",
		// 首关键字合法的写语句变体。
		"with x as (select 1) insert into t select * from x",
		"select * from t insert overwrite table t2 select * from t",
	}
	for _, sqlText := range rejected {
		if readOnlySQL(sqlText) {
			t.Fatalf("readOnlySQL(%q) = true, want false", sqlText)
		}
	}
}

func TestCredentialPrecedenceAndLimits(t *testing.T) {
	request := connectionRequest("http://host:8085")
	request.Connection.ExternalConfig["username"] = "config-user"
	request.Connection.ExternalConfig["password"] = "config-password"
	if got := connectionUsername(request); got != "probe-user" {
		t.Fatalf("username = %q", got)
	}
	if got := connectionPassword(request); got != "probe-password" {
		t.Fatalf("password precedence failed")
	}

	secretOnly := Request{}
	secretOnly.Connection.Secrets = map[string]any{"username": "secret-user", "password": "secret-pass"}
	if got := connectionUsername(secretOnly); got != "secret-user" {
		t.Fatalf("secret username = %q", got)
	}
	if got := connectionPassword(secretOnly); got != "secret-pass" {
		t.Fatalf("secret password not read")
	}

	if got := clampLimit(0, 50, 500); got != 50 {
		t.Fatalf("clampLimit fallback = %d", got)
	}
	if got := clampLimit(9999, 50, 500); got != 500 {
		t.Fatalf("clampLimit max = %d", got)
	}
	if got := clampLimit(10, 50, 500); got != 10 {
		t.Fatalf("clampLimit value = %d", got)
	}
}
