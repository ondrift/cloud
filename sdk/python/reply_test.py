"""reply_test.py - the local server writes a reply as the declared format says.

Run: python3 sdk/python/reply_test.py

The cases are conformance/reply_cases.json, which every SDK is held to.
"""

import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import drift  # noqa: E402

with open(os.path.join(HERE, "..", "conformance", "reply_cases.json"), encoding="utf-8") as f:
    CASES = json.load(f)["cases"]

failures = 0
print("Python SDK - the local server writes the declared response format")
for case in CASES:
    os.environ["DRIFT_RESPONSE"] = case["response"]
    status, body, headers = drift._render_response(case["reply"])
    content_type = next((v for k, v in headers.items() if k.lower() == "content-type"), None)
    if "json" in case:
        body_ok = json.loads(body) == case["json"]
    else:
        body_ok = body == case["text"].encode("utf-8")
    if status == case["status"] and content_type == case["content_type"] and body_ok:
        print(f"  ok   {case['name']}")
    else:
        failures += 1
        print(f"  FAIL {case['name']}: {status} {content_type} {body!r}")

print("every case passed" if failures == 0 else f"{failures} case(s) failed")
sys.exit(1 if failures else 0)
