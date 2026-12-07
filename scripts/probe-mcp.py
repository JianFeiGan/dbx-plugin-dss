"""Drive the DSS sidecar's MCP bridge over JSON Lines with a fake DSS console.

Checks:
  - plugin/initialize and mcp/tools (10 read-only tools, all declare connectionId);
  - connection/test and connection/connect through a DSS login (cookie session);
  - session cookie is established by /user/login and reused for later calls;
  - list_workspaces / list_projects (explicit and auto workspace id);
  - list_databases / list_tables / search_tables filtering and limit;
  - get_table_schema aggregates getTableBaseInfo + getTableFieldsInfo;
  - get_table_statistics sends pageSize/pageNow/partitionSort with clamping;
  - list_partitions and list_udfs;
  - execute_sql rejects write statements before reaching the entrance,
    submits hive/hql, polls status until terminal, reads result rows,
    and surfaces platform job failures (22004) without a tool error;
  - auto re-login once after a 401 / status -1 session loss;
  - missing arguments and unknown tools are rejected without extra upstream calls.

Usage:
  python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dss
"""

import argparse
import json
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

PASSWORD = "probe-password"
USERNAME = "probe-user"
COOKIE_NAME = "linkis_user_session_ticket_id_v1"
COOKIE_VALUE = "probe-session"

LOGIN_CALLS = 0
SESSION_VALID = True
LAST_QUERY = {}
LAST_BODY = {}
CALL_COUNTS = {}
TABLES_CALLS = 0
EXECUTE_CALLS = 0
STATUS_CALLS = {}


class FakeDSS(BaseHTTPRequestHandler):
    def log_message(self, *args):  # silence
        pass

    def _send(self, payload, code=200, cookie=None):
        body = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        if cookie:
            self.send_header("Set-Cookie", cookie)
        self.end_headers()
        self.wfile.write(body)

    def _envelope(self, path, data):
        self._send({"method": path, "status": 0, "message": "OK", "data": data})

    def _logged_in(self):
        cookies = self.headers.get("Cookie") or ""
        return f"{COOKIE_NAME}={COOKIE_VALUE}" in cookies

    def _deny(self, path):
        self._send({"method": path, "status": -1, "message": "not logged in", "data": None}, 401)

    def _query(self):
        return {key: values[0] for key, values in parse_qs(urlparse(self.path).query).items()}

    def do_GET(self):
        global SESSION_VALID, LAST_QUERY, CALL_COUNTS, TABLES_CALLS
        path = self.path.split("?")[0]
        CALL_COUNTS[path] = CALL_COUNTS.get(path, 0) + 1
        LAST_QUERY = self._query()
        if path.startswith("/api/rest_j/v1/entrance/") and path.endswith("/status"):
            exec_id = path[len("/api/rest_j/v1/entrance/"):-len("/status")]
            STATUS_CALLS[exec_id] = STATUS_CALLS.get(exec_id, 0) + 1
            if exec_id == "exec_probe_ok":
                status = "Running" if STATUS_CALLS[exec_id] == 1 else "Succeed"
            else:
                status = "Failed"
            self._envelope(path, {"status": status, "execID": exec_id})
            return
        if not SESSION_VALID:
            SESSION_VALID = True
            self._deny(path)
            return
        if not self._logged_in():
            self._deny(path)
            return
        if path == "/api/rest_j/v1/dss/framework/workspace/workspaces":
            self._envelope(path, {"workspaces": [
                {"id": 7, "name": "probe_ws", "workspaceType": "WT", "createBy": "probe"},
            ]})
            return
        if path == "/api/rest_j/v1/datasource/dbs":
            self._envelope(path, {"dbs": [{"dbName": "probe_db"}, {"dbName": "probe_db2"}]})
            return
        if path == "/api/rest_j/v1/datasource/tables":
            TABLES_CALLS += 1
            database = LAST_QUERY.get("database")
            if database != "probe_db":
                self._send({"method": path, "status": 400, "message": "database not found"}, 400)
                return
            self._envelope(path, {"tables": [
                {"tableName": "probe_table", "isView": False, "createdBy": "probe",
                 "createdAt": 1700000000000, "lastAccessAt": 1700000100000},
            ]})
            return
        if path == "/api/rest_j/v1/datasource/getTableBaseInfo":
            if LAST_QUERY.get("tableName") != "probe_table":
                self._send({"method": path, "status": 404, "message": "table not found"}, 404)
                return
            self._envelope(path, {"tableBaseInfo": {
                "base": {"creator": "probe", "comment": "probe table comment",
                         "partitionTable": True, "location": "hdfs://probe/db/table"},
                "tableName": "probe_table",
            }})
            return
        if path == "/api/rest_j/v1/datasource/getTableFieldsInfo":
            self._envelope(path, {"tableFieldsInfo": [
                {"name": "id", "type": "bigint", "comment": "primary key", "partitionField": False},
                {"name": "dt", "type": "string", "comment": "", "partitionField": True},
            ]})
            return
        if path == "/api/rest_j/v1/datasource/getTableStatisticInfo":
            self._envelope(path, {
                "tableStatisticInfo": {
                    "rowNum": 100, "fileNum": 2, "tableSize": 2048,
                    "partitionNum": 1, "fieldNum": 2, "updateTime": 1700000200000,
                },
                "partitionList": [{"dt": "2024-01-01"}],
            })
            return
        if path == "/api/rest_j/v1/datasource/partitions":
            self._envelope(path, {
                "isPartitionTable": True,
                "partitionField": "dt",
                "partitions": [{"dt": "2024-01-01"}, {"dt": "2024-01-02"}],
            })
            return
        if path == "/api/rest_j/v1/datasource/all":
            self._envelope(path, {"dbs": [
                {"databaseName": "probe_db", "tables": [
                    {"tableName": "probe_table", "isView": False, "createdBy": "probe",
                     "createdAt": 1, "lastAccessAt": 2},
                ]},
                {"databaseName": "other_db", "tables": [
                    {"tableName": "probe_orders", "isView": False, "createdBy": "probe",
                     "createdAt": 3, "lastAccessAt": 4},
                    {"tableName": "unrelated", "isView": True, "createdBy": "probe",
                     "createdAt": 5, "lastAccessAt": 6},
                ]},
            ]})
            return
        if path == "/api/rest_j/v1/jobhistory/list":
            task_id = LAST_QUERY.get("taskID")
            if task_id == "555":
                self._envelope(path, {"tasks": [
                    {"taskID": 555, "status": "Succeed", "errCode": 0, "errDesc": "",
                     "resultLocation": "hdfs://probe/result/555", "engineType": "hive"},
                ]})
            elif task_id == "556":
                self._envelope(path, {"tasks": [
                    {"taskID": 556, "status": "Failed", "errCode": 22004,
                     "errDesc": "用户probe-user在机器不存在，请确认是否申请了相关权限", "engineType": "hive"},
                ]})
            else:
                self._envelope(path, {"tasks": []})
            return
        if path == "/api/rest_j/v1/filesystem/getDirFileTrees":
            self._envelope(path, {"dirFileTrees": {
                "path": LAST_QUERY.get("path"),
                "children": [{"path": "hdfs://probe/result/555/_0", "name": "_0"}],
            }})
            return
        if path == "/api/rest_j/v1/filesystem/openFile":
            self._envelope(path, {
                "metadata": ["id", "name"],
                "fileContent": [[1, "a"], [2, "b"]],
                "totalLine": 2,
                "type": "table",
            })
            return
        self._send({"method": path, "status": 404, "message": "not found"}, 404)

    def do_POST(self):
        global LOGIN_CALLS, LAST_BODY, TABLES_CALLS, EXECUTE_CALLS
        length = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(length).decode("utf-8", "replace")
        body = json.loads(raw) if raw else {}
        path = self.path.split("?")[0]
        LAST_BODY = body
        if path == "/api/rest_j/v1/entrance/execute":
            EXECUTE_CALLS += 1
            code = str(body.get("executionCode") or "")
            if "boom" in code:
                self._envelope(path, {"taskID": 556, "execID": "exec_probe_fail"})
            else:
                self._envelope(path, {"taskID": 555, "execID": "exec_probe_ok"})
            return
        if path == "/api/rest_j/v1/user/login":
            LOGIN_CALLS += 1
            if body.get("userName") != USERNAME or body.get("password") != PASSWORD:
                self._send({"method": path, "status": -1, "message": "Login failed", "data": None}, 200)
                return
            self._send(
                {"method": path, "status": 0, "message": "login successful",
                 "data": {"userName": USERNAME}},
                cookie=f"{COOKIE_NAME}={COOKIE_VALUE}; Path=/; HttpOnly",
            )
            return
        if not self._logged_in():
            self._deny(path)
            return
        if path == "/api/rest_j/v1/dss/framework/project/getAllProjects":
            if body.get("workspaceId") != 7:
                self._send({"method": path, "status": 400, "message": "workspace not found"}, 400)
                return
            self._envelope(path, {"projects": [
                {"id": 101, "name": "probe_project", "createBy": "probe"},
            ]})
            return
        if path == "/api/rest_j/v1/udf/all":
            self._envelope(path, {"udfTree": [
                {"name": "probe_udf", "type": "spark", "description": "probe function"},
            ]})
            return
        self._send({"method": path, "status": 404, "message": "not found"}, 404)


def call(proc, message):
    proc.stdin.write(json.dumps(message) + "\n")
    proc.stdin.flush()
    line = proc.stdout.readline().strip()
    return json.loads(line) if line else {}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--exe", required=True)
    args = parser.parse_args()

    server = ThreadingHTTPServer(("127.0.0.1", 0), FakeDSS)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]
    base_url = f"http://127.0.0.1:{port}"

    proc = subprocess.Popen(
        [args.exe],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )

    def lifecycle(connection_id, username=USERNAME, password=PASSWORD, base=None):
        return {
            "connection": {
                "id": connection_id,
                "name": "DSS",
                "username": username,
                "password": password,
                "external_config": {"base_url": base or base_url},
            },
            "runtime": {"host": "127.0.0.1", "port": port},
        }

    good = lifecycle("conn-probe")
    bad = lifecycle("conn-bad", password="wrong-password")

    checks = []
    request_id = [0]

    def rpc(method, params):
        request_id[0] += 1
        return call(proc, {"jsonrpc": "2.0", "id": request_id[0], "method": method, "params": params})

    def mcp_call(tool, arguments, life=good):
        return rpc("mcp/call", {"tool": tool, "arguments": arguments, "lifecycle": life})

    def text_of(response):
        return response.get("result", {}).get("content", [{}])[0].get("text", "")

    def is_error(response):
        return response.get("result", {}).get("isError") is True

    def payload(response):
        try:
            return json.loads(text_of(response))
        except (TypeError, ValueError):
            return {}

    try:
        init = rpc("plugin/initialize", {"host": {"protocolVersions": [1]}})
        checks.append(("initialize", "result" in init))

        test = rpc("connection/test", good)
        test_result = test.get("result", {})
        checks.append(
            ("connection/test logs in and lists workspaces",
             test_result.get("success") is True and test_result.get("workspaceCount") == 1)
        )
        checks.append(("login sends userName/password", LOGIN_CALLS == 1 and LAST_BODY.get("userName") == USERNAME))

        connect = rpc("connection/connect", good)
        checks.append(("connection/connect succeeds", connect.get("result", {}).get("success") is True))

        tools = rpc("mcp/tools", {})
        tool_list = tools.get("result", {}).get("tools", [])
        names = {tool.get("name") for tool in tool_list}
        expected = {
            "list_workspaces", "list_projects", "list_databases", "list_tables",
            "search_tables", "get_table_schema", "get_table_statistics",
            "list_partitions", "list_udfs", "execute_sql",
        }
        checks.append(("10 tools listed", len(tool_list) == 10))
        checks.append(("all expected tools present", expected <= names))
        checks.append(("all tools read-only", all(
            tool.get("annotations", {}).get("readOnlyHint") is True for tool in tool_list)))
        checks.append(("all tools declare connectionId", all(
            "connectionId" in tool.get("inputSchema", {}).get("properties", {}) for tool in tool_list)))

        workspaces = mcp_call("list_workspaces", {})
        checks.append(("list_workspaces returns workspace", not is_error(workspaces) and "probe_ws" in text_of(workspaces)))

        projects = mcp_call("list_projects", {"workspaceId": 7})
        checks.append(("list_projects returns project", not is_error(projects) and "probe_project" in text_of(projects)))

        auto_projects = mcp_call("list_projects", {})
        checks.append(
            ("list_projects auto-selects single workspace",
             not is_error(auto_projects) and payload(auto_projects).get("workspaceId") == 7)
        )

        databases = mcp_call("list_databases", {})
        checks.append(
            ("list_databases returns names",
             not is_error(databases) and payload(databases).get("databases") == ["probe_db", "probe_db2"])
        )

        tables = mcp_call("list_tables", {"database": "probe_db"})
        checks.append(("list_tables returns table", not is_error(tables) and "probe_table" in text_of(tables)))

        search = mcp_call("search_tables", {"keyword": "orders"})
        search_payload = payload(search)
        checks.append(
            ("search_tables filters by table name",
             not is_error(search)
             and search_payload.get("total") == 1
             and search_payload.get("tables", [{}])[0].get("database") == "other_db")
        )

        search_db = mcp_call("search_tables", {"keyword": "probe_db"})
        checks.append(
            ("search_tables also matches database name",
             not is_error(search_db) and payload(search_db).get("total") == 1)
        )

        limited = mcp_call("search_tables", {"keyword": "probe", "limit": 1})
        checks.append(
            ("search_tables clamps limit",
             not is_error(limited) and payload(limited).get("total") == 1 and payload(limited).get("limit") == 1)
        )

        before_tables = TABLES_CALLS
        schema = mcp_call("get_table_schema", {"database": "probe_db", "table": "probe_table"})
        schema_payload = payload(schema)
        checks.append(
            ("get_table_schema aggregates base info and fields",
             not is_error(schema)
             and schema_payload.get("fieldCount") == 2
             and schema_payload.get("fields", [{}])[0].get("name") == "id"
             and schema_payload.get("baseInfo", {}).get("base", {}).get("comment") == "probe table comment")
        )
        checks.append(("get_table_schema sends tableName", LAST_QUERY.get("tableName") == "probe_table"))

        stats = mcp_call(
            "get_table_statistics",
            {"database": "probe_db", "table": "probe_table", "pageSize": 99999, "pageNow": 0},
        )
        checks.append(
            ("get_table_statistics returns statistics",
             not is_error(stats) and "rowNum" in text_of(stats) and "2024-01-01" in text_of(stats))
        )
        checks.append(
            ("statistics query clamps pageSize and defaults pageNow/partitionSort",
             LAST_QUERY.get("pageSize") == "1000"
             and LAST_QUERY.get("pageNow") == "1"
             and LAST_QUERY.get("partitionSort") == "desc"
             and LAST_QUERY.get("tableName") == "probe_table")
        )

        partitions = mcp_call("list_partitions", {"database": "probe_db", "table": "probe_table"})
        checks.append(
            ("list_partitions returns partitions",
             not is_error(partitions)
             and payload(partitions).get("isPartitionTable") is True
             and len(payload(partitions).get("partitions", [])) == 2)
        )

        udfs = mcp_call("list_udfs", {})
        checks.append(("list_udfs returns udf tree", not is_error(udfs) and "probe_udf" in text_of(udfs)))

        before_executes = EXECUTE_CALLS
        denied = mcp_call("execute_sql", {"sql": "use probe_db; drop table probe_table"})
        checks.append(("execute_sql rejects write statements", is_error(denied) and "只读" in text_of(denied)))

        bad_engine = mcp_call("execute_sql", {"sql": "select 1", "engine": "python"})
        checks.append(
            ("execute_sql rejects non-SQL engines",
             is_error(bad_engine) and "仅支持 SQL 引擎" in text_of(bad_engine))
        )
        with_insert = mcp_call("execute_sql", {"sql": "with x as (select 1) insert into t select * from x"})
        checks.append(
            ("execute_sql rejects with-insert",
             is_error(with_insert) and "仅允许只读语句" in text_of(with_insert))
        )
        missing_sql = mcp_call("execute_sql", {})
        checks.append(("execute_sql requires sql", is_error(missing_sql)))
        checks.append(("rejected sql never reaches the entrance", EXECUTE_CALLS == before_executes))

        query = mcp_call("execute_sql", {"sql": "select * from probe_table limit 1"})
        query_payload = payload(query)
        query_result = query_payload.get("result") or {}
        checks.append(
            ("execute_sql returns Succeed with result rows",
             not is_error(query)
             and query_payload.get("status") == "Succeed"
             and query_payload.get("taskID") == 555
             and query_result.get("bodyRows") == [[1, "a"], [2, "b"]]
             and query_result.get("headRows") == ["id", "name"]
             and query_result.get("path") == "hdfs://probe/result/555/_0"))
        checks.append(
            ("execute_sql submits hive/hql payload with read-only shape",
             LAST_BODY.get("executeApplicationName") == "hive"
             and LAST_BODY.get("runType") == "hql"
             and LAST_BODY.get("executionCode") == "select * from probe_table limit 1"
             and "labels" not in LAST_BODY))
        checks.append(("execute_sql polls until terminal", STATUS_CALLS.get("exec_probe_ok") == 2))

        failed = mcp_call("execute_sql", {"sql": "select boom"})
        failed_payload = payload(failed)
        checks.append(
            ("execute_sql surfaces platform failure without tool error",
             not is_error(failed)
             and failed_payload.get("status") == "Failed"
             and failed_payload.get("errCode") == 22004
             and "在机器不存在" in str(failed_payload.get("errDesc"))))

        unknown = mcp_call("delete_everything", {})
        checks.append(("unknown tool rejected", is_error(unknown)))

        missing_db = mcp_call("list_tables", {})
        checks.append(("missing database rejected", is_error(missing_db)))
        checks.append(("invalid requests never reach /datasource/tables", TABLES_CALLS == before_tables))

        bad_login = mcp_call("list_workspaces", {}, bad)
        checks.append(("bad credentials rejected", is_error(bad_login) and "登录失败" in text_of(bad_login)))

        # Force one session loss; the client must re-login once and retry.
        global SESSION_VALID
        SESSION_VALID = False
        before_logins = LOGIN_CALLS
        recovered = mcp_call("list_databases", {})
        checks.append(
            ("session loss triggers one re-login and retry",
             not is_error(recovered) and LOGIN_CALLS == before_logins + 1 and "probe_db" in text_of(recovered))
        )

        ping = rpc("dss/ping", {"connectionId": "conn-probe"})
        checks.append(("dss/ping", ping.get("result", {}).get("ok") is True))
    finally:
        proc.terminate()

    width = max(len(name) for name, _ in checks)
    for name, ok in checks:
        print(f"{'PASS' if ok else 'FAIL'} {name.ljust(width)}")
    if not all(ok for _, ok in checks):
        raise SystemExit(1)
    print("PROBE PASS")


if __name__ == "__main__":
    main()
