//! The SQL calls against a stand-in for a slice's SQL routes, which answers as
//! the slice does (src/slice/src/backbone/sql.rs in the platform): a refusal is
//! a status and `{"error": ...}`, a commit or a rollback is 204, and so is the
//! rollback of a transaction that is already gone.
//!
//! An integration test, so it is its own process: BACKBONE_URL is process-wide.

use drift_sdk::backbone;
use serde_json::{json, Value};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpListener;

/// Start the stand-in and return its base URL. A statement holding `missing` is
/// refused, as are every call on the database `refused` and every end of the
/// transaction it hands out for the database `doomed`.
fn start_slice() -> String {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = listener.local_addr().unwrap().port();
    std::thread::spawn(move || {
        for stream in listener.incoming() {
            let Ok(mut stream) = stream else { continue };
            let mut reader = BufReader::new(stream.try_clone().unwrap());
            let mut line = String::new();
            if reader.read_line(&mut line).is_err() {
                continue;
            }
            let path = line.split_whitespace().nth(1).unwrap_or("").to_string();
            let mut length = 0usize;
            loop {
                let mut h = String::new();
                if reader.read_line(&mut h).is_err() || h.trim().is_empty() {
                    break;
                }
                if let Some((k, v)) = h.split_once(':') {
                    if k.trim().eq_ignore_ascii_case("content-length") {
                        length = v.trim().parse().unwrap_or(0);
                    }
                }
            }
            let mut raw = vec![0u8; length];
            let _ = reader.read_exact(&mut raw);
            let req: Value = serde_json::from_slice(&raw).unwrap_or(Value::Null);
            let field = |name: &str| req.get(name).and_then(Value::as_str).unwrap_or("").to_string();
            let (db, sql, tx) = (field("db"), field("sql"), field("tx"));
            let refusal = |why: &str| (400u16, Some(json!({ "error": why })));
            let (status, reply) = match path.as_str() {
                _ if db == "refused" => refusal("too many databases"),
                "/sql/query" | "/sql/execute" if sql.contains("missing") => refusal("no such table: missing"),
                "/sql/query" => (200, Some(json!({"columns": ["id"], "rows": []}))),
                "/sql/execute" => (200, Some(json!({"rows_affected": 2, "last_insert_id": 9}))),
                "/sql/begin" => (200, Some(json!({ "tx": db }))),
                "/sql/commit" if tx == "doomed" => refusal("sql: unknown transaction token"),
                "/sql/rollback" if tx == "doomed" => refusal("cannot rollback"),
                "/sql/commit" | "/sql/rollback" => (204, None),
                _ => (404, Some(json!({"error": "not found"}))),
            };
            let text = reply.map(|v| v.to_string()).unwrap_or_default();
            let _ = write!(
                stream,
                "HTTP/1.1 {status} X\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{text}",
                text.len()
            );
        }
    });
    format!("http://127.0.0.1:{port}")
}

#[track_caller]
fn refused<T>(result: Result<T, String>, route: &str, words: &str) {
    let want = format!("drift: backbone {route}: HTTP 400: {{\"error\":\"{words}\"}}");
    assert_eq!(result.err(), Some(want));
}

#[track_caller]
fn unreached<T>(result: Result<T, String>, route: &str) {
    let err = result.err().expect("a call that never arrived is an error");
    assert!(err.starts_with(&format!("drift: backbone {route}: ")), "got {err}");
}

/// One test, so nothing else in this process reads BACKBONE_URL meanwhile.
#[test]
fn sql_calls_say_when_they_fail() {
    // Without a database: statements find and change nothing, and there is no
    // transaction.
    std::env::set_var("BACKBONE_URL", "");
    let db = backbone::sql("app");
    assert!(db.query("SELECT 1", &[]).unwrap().is_empty());
    assert_eq!(db.execute("DELETE FROM t", &[]).unwrap().rows_affected, 0);
    let err = db.begin().err().expect("a local run has no transaction");
    assert!(err.starts_with("drift: backbone sql/begin: "), "got {err}");

    let slice = start_slice();
    std::env::set_var("BACKBONE_URL", &slice);

    // No rows is a result, not an error.
    assert!(db.query("SELECT * FROM t", &[]).unwrap().is_empty());
    let done = db.execute("UPDATE t SET a = 1", &[]).unwrap();
    assert_eq!((done.rows_affected, done.last_insert_id), (2, 9));

    refused(db.query("SELECT * FROM missing", &[]), "sql/query", "no such table: missing");
    refused(db.execute("DELETE FROM missing", &[]), "sql/execute", "no such table: missing");
    refused(backbone::sql("refused").begin(), "sql/begin", "too many databases");

    let tx = db.begin().unwrap();
    assert!(tx.query("SELECT * FROM t", &[]).unwrap().is_empty());
    assert_eq!(tx.execute("UPDATE t SET a = 1", &[]).unwrap().rows_affected, 2);
    refused(tx.query("SELECT * FROM missing", &[]), "sql/query", "no such table: missing");
    refused(tx.execute("DELETE FROM missing", &[]), "sql/execute", "no such table: missing");
    assert_eq!(tx.commit(), Ok(()));
    // The slice answers 204 to the rollback of a transaction that is gone.
    assert_eq!(tx.rollback(), Ok(()));

    let doomed = backbone::sql("doomed").begin().unwrap();
    refused(doomed.commit(), "sql/commit", "sql: unknown transaction token");
    refused(doomed.rollback(), "sql/rollback", "cannot rollback");

    // A port nothing listens on any more.
    let closed = TcpListener::bind("127.0.0.1:0").unwrap().local_addr().unwrap().port();
    let open = db.begin().unwrap();
    std::env::set_var("BACKBONE_URL", format!("http://127.0.0.1:{closed}"));
    unreached(db.query("SELECT 1", &[]), "sql/query");
    unreached(db.execute("DELETE FROM t", &[]), "sql/execute");
    unreached(db.begin(), "sql/begin");
    unreached(open.query("SELECT 1", &[]), "sql/query");
    unreached(open.execute("DELETE FROM t", &[]), "sql/execute");
    unreached(open.commit(), "sql/commit");
    unreached(open.rollback(), "sql/rollback");
}
