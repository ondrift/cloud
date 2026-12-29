#!/usr/bin/env python3
"""The local database `drift atomic run --sql` starts, for the sql_local_ cases.

It runs no SQL. It records which route each call came on and with which
transaction, and answers a query of `log` with that record, which it then
empties. It prints its port and serves until it is stopped.
"""

import json
from http.server import BaseHTTPRequestHandler, HTTPServer

calls = []


class Handler(BaseHTTPRequestHandler):
    def read_body(self):
        if self.headers.get("Transfer-Encoding") != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length", 0)))
        raw = b""
        while size := int(self.rfile.readline(), 16):
            raw += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return raw

    def do_POST(self):
        body = json.loads(self.read_body() or b"{}")
        if body.get("sql") == "log":
            self.reply({"columns": ["call"], "rows": [[c] for c in calls]})
            calls.clear()
            return
        calls.append(f"{self.path} {body.get('tx', '')}".strip())
        if self.path == "/sql/query":
            self.reply({"columns": ["db"], "rows": [[body.get("db")]]})
        elif self.path == "/sql/execute":
            self.reply({"rows_affected": 1, "last_insert_id": 7})
        elif self.path == "/sql/begin":
            self.reply({"tx": "t1"})
        else:
            self.send_response(204)
            self.end_headers()

    def reply(self, value):
        raw = json.dumps(value).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, fmt, *args):
        pass


server = HTTPServer(("127.0.0.1", 0), Handler)
print(server.server_port, flush=True)
server.serve_forever()
