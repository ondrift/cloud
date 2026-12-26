# reply_test.rb — the local server writes a reply as the declared format says.
#
# Run: ruby sdk/ruby/reply_test.rb
#
# The cases are conformance/reply_cases.json, which every SDK is held to.

require 'json'
require_relative 'drift'

cases = JSON.parse(File.read(File.join(__dir__, '..', 'conformance', 'reply_cases.json')))['cases']

failures = 0
puts 'Ruby SDK — the local server writes the declared response format'
cases.each do |c|
  ENV['DRIFT_RESPONSE'] = c['response']
  status, body, headers = Drift._render_response(c['reply'])
  content_type = headers.find { |k, _| k.casecmp?('content-type') }&.last
  body_ok = c.key?('json') ? JSON.parse(body) == c['json'] : body.b == c['text'].b
  if status == c['status'] && content_type == c['content_type'] && body_ok
    puts "  ok   #{c['name']}"
  else
    failures += 1
    puts "  FAIL #{c['name']}: #{status} #{content_type.inspect} #{body.inspect}"
  end
end

puts(failures.zero? ? 'every case passed' : "#{failures} case(s) failed")
exit(failures.zero? ? 0 : 1)
