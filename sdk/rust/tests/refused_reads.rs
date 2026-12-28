//! Secret and cache reads against a stand-in for a slice that refuses them.
//!
//! The stand-in answers as the slice does: a secret asked for over HTTP is 401
//! with a plain sentence, the same on every slice, and a cache key that is not
//! there is 404 with a JSON error. Neither is a value.
//!
//! An integration test, so it is its own process: BACKBONE_URL is process-wide,
//! and the library's unit tests read the local store. One test, for the same
//! reason.

use drift_sdk::backbone::{cache, secret};
use serde_json::json;
use std::io::{BufRead, BufReader, Write};
use std::net::TcpListener;

const REFUSAL: &str = "unauthorized: valid X-Internal-Token required";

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
            loop {
                let mut h = String::new();
                if reader.read_line(&mut h).is_err() || h.trim().is_empty() {
                    break;
                }
            }
            let target = line.split_whitespace().nth(1).unwrap_or("");
            let (status, body) = match target {
                "/secret/get?name=GONE" => ("404 Not Found", r#"{"error":"secret not found"}"#),
                t if t.starts_with("/secret/") => ("401 Unauthorized", REFUSAL),
                "/cache/get?key=text" => ("200 OK", "plain words"),
                "/cache/get?key=object" => ("200 OK", r#"{"error":"a value of the owner's own"}"#),
                "/cache/get?key=broken" => ("500 Internal Server Error", r#"{"error":"try again"}"#),
                _ => ("404 Not Found", r#"{"error":"key not found"}"#),
            };
            let _ = write!(
                stream,
                "HTTP/1.1 {status}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
        }
    });
    format!("http://127.0.0.1:{port}")
}

#[test]
fn a_refused_read_is_never_a_value() {
    std::env::set_var("BACKBONE_URL", start_slice());

    // A declared secret comes from the environment, an empty one included.
    std::env::set_var("DRIFT_SECRET_API_KEY", "key-one");
    std::env::set_var("DRIFT_SECRET_BLANK", "");
    assert_eq!(secret::get("API_KEY"), "key-one");
    assert_eq!(secret::try_get("blank"), Ok(String::new()));

    // One that is not declared is an error that names it, and `get` stops the
    // handler: it answers neither the refusal nor an empty text.
    for name in ["UNDECLARED", "GONE"] {
        let err = secret::try_get(name).unwrap_err();
        assert!(err.contains(name) && err.contains("this function has none by that name"), "{err}");
        assert!(std::panic::catch_unwind(|| secret::get(name)).is_err(), "secret::get({name}) answered");
    }

    // A key that is not there, or could not be read, is no value; one that is
    // there is, whatever it looks like.
    assert_eq!(cache::get("missing"), None);
    assert_eq!(cache::get("broken"), None);
    assert_eq!(cache::get("text"), Some(json!("plain words")));
    assert_eq!(cache::get("object"), Some(json!({"error": "a value of the owner's own"})));

    // A slice that cannot be reached is an error for a secret, not an empty one.
    std::env::set_var("BACKBONE_URL", "http://127.0.0.1:1");
    let err = secret::try_get("UNDECLARED").unwrap_err();
    assert!(!err.contains("none by that name"), "it was not asked, so it is not known: {err}");
    assert_eq!(cache::get("text"), None);
}
