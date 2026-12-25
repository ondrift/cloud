"""A stored file comes back byte for byte.

    python3 python/blob_test.py

A blob is whatever the caller stored: a photo, a PDF, a JSON document. This
stands up a loopback server that keeps and serves bytes as a slice does, and
asks that the SDK hands back exactly what was stored, neither decoded as text
nor parsed as JSON.
"""

import os
import sys
import threading
import urllib.error
from http.server import BaseHTTPRequestHandler, HTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

STORED = {}


class Slice(BaseHTTPRequestHandler):
    def answer(self, status, raw):
        self.send_response(status)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_POST(self):  # noqa: N802
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if "bucket=full" in self.path:
            return self.answer(507, b"the blob store is full")
        STORED[self.path.split("?", 1)[1]] = raw
        return self.answer(200, b"")

    def do_GET(self):  # noqa: N802
        where = self.path.split("?", 1)[1]
        if where not in STORED:
            return self.answer(404, b"no object in bucket photos")
        return self.answer(200, STORED[where])

    def log_message(self, *_):
        pass


def main():
    server = HTTPServer(("127.0.0.1", 0), Slice)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    os.environ["BACKBONE_URL"] = f"http://127.0.0.1:{server.server_port}"
    import drift  # noqa: E402  (BACKBONE_URL is read on first use)

    blob = drift.backbone.blob
    failures = []

    for what, data in {
        "bytes that are not text": bytes(range(256)),
        "a JSON document": b'{"n": 1}',
        "plain text": "voilà".encode("utf-8"),
        "an empty file": b"",
    }.items():
        blob.put("photos/one", data)
        got = blob.get("photos/one")
        if got != data or not isinstance(got, bytes):
            failures.append(f"{what}: stored {data[:20]!r}, got {got!r:.60}")
        else:
            print(f"  ✓ {what} comes back as it was stored")

    for what, words, call in (
        ("a read of what was never stored", "no object in bucket photos", lambda: blob.get("photos/none")),
        ("a refused write", "the blob store is full", lambda: blob.put("full/one", b"x")),
    ):
        try:
            call()
            failures.append(f"{what} raised nothing")
        except urllib.error.HTTPError as e:
            if words not in str(e):
                failures.append(f"{what}: the error {str(e)!r} does not carry the slice's words")
            else:
                print(f"  ✓ {what} is an error with the slice's own words")

    server.shutdown()
    if failures:
        for f in failures:
            print(f"  ✗ {f}")
        sys.exit(1)
    print("\n✅ every case passed")


if __name__ == "__main__":
    main()
