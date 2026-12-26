<?php
// reply_test.php — the local server writes a reply as the declared format says.
//
// Run: php sdk/php/reply_test.php
//
// The cases are conformance/reply_cases.json, which every SDK is held to.

require_once __DIR__ . '/drift.php';

$cases = json_decode(file_get_contents(__DIR__ . '/../conformance/reply_cases.json'), true)['cases'];

$failures = 0;
echo "PHP SDK — the local server writes the declared response format\n";
foreach ($cases as $c) {
    putenv('DRIFT_RESPONSE=' . $c['response']);
    [$status, $body, $headers] = \Drift\_render_response($c['reply']);
    $contentType = array_change_key_case($headers)['content-type'] ?? null;
    $bodyOk = array_key_exists('json', $c)
        ? json_decode($body, true) == $c['json']
        : $body === $c['text'];
    if ($status === $c['status'] && $contentType === $c['content_type'] && $bodyOk) {
        echo "  ok   {$c['name']}\n";
    } else {
        $failures++;
        echo "  FAIL {$c['name']}: $status " . var_export($contentType, true) . " $body\n";
    }
}

echo $failures === 0 ? "every case passed\n" : "$failures case(s) failed\n";
exit($failures === 0 ? 0 : 1);
