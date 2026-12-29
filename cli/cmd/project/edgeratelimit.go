// edgeratelimit.go — `edge.rate_limit`, the slice's requests per minute, and
// `edge.rate_limit_per_address`, the requests per minute one address may make.
//
// The file writes a rate as `N/s`, `N/min` or `N/h`; the slice holds a whole
// number of requests per minute, so the compiler converts the rate here and
// refuses one that does not convert. The slice's own rate is part of its shape
// (the same field as `limits.requests_per_minute`), so `drift plan` shows and
// prices it with the rest of the shape. The rate for one address is no part of
// it: nothing prices it, and the document carries it beside the allow list.
package project

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// maxAddressRPM is the most requests per minute one address may be given. The
// platform bounds it alike on every slice.
const maxAddressRPM = 60000

// rateLimitShape is the written form: a whole count over one window.
var rateLimitShape = regexp.MustCompile(`^([0-9]+)/(s|min|h)$`)

// rateLimitRPM converts a declared rate into the requests per minute the slice
// holds. It refuses a rate below one per minute, and a per-hour rate that is
// not a whole number per minute, rather than holding a different rate from the
// one the file states. attr is the attribute the rate was written in, which a
// refusal names.
func rateLimitRPM(attr string, declared any) (int, error) {
	raw, ok := declared.(string)
	if !ok {
		return 0, fmt.Errorf("%s: %v is not a rate; write it as N/s, N/min or N/h, such as \"600/min\"", attr, declared)
	}
	match := rateLimitShape.FindStringSubmatch(raw)
	if match == nil {
		return 0, fmt.Errorf("%s: %q is not a rate; write it as N/s, N/min or N/h, such as \"600/min\"", attr, raw)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil || n > math.MaxInt32 {
		return 0, fmt.Errorf("%s: %q is too large", attr, raw)
	}

	var rpm int
	switch match[2] {
	case "s":
		if n > math.MaxInt32/60 {
			return 0, fmt.Errorf("%s: %q is too large", attr, raw)
		}
		rpm = n * 60
	case "min":
		rpm = n
	case "h":
		if n >= 60 && n%60 != 0 {
			return 0, fmt.Errorf("%s: %q is %s requests per minute, and a slice holds a whole number "+
				"per minute; write a multiple of 60/h, such as \"%d/h\" or \"%d/h\"",
				attr, raw, strconv.FormatFloat(float64(n)/60, 'f', -1, 64), n/60*60, (n/60+1)*60)
		}
		rpm = n / 60
	}
	if rpm < 1 {
		return 0, fmt.Errorf("%s: %q is below one request per minute, the smallest rate a slice holds; "+
			"the smallest you can write is \"1/min\" (or \"60/h\")", attr, raw)
	}
	return rpm, nil
}

// addressRPM is rateLimitRPM for the rate one address may make, which has a most.
func addressRPM(attr, raw string) (int, error) {
	rpm, err := rateLimitRPM(attr, raw)
	if err == nil && rpm > maxAddressRPM {
		return 0, fmt.Errorf("%s: %q is more than %d requests per minute, the most it can be; write \"%d/min\" or less",
			attr, raw, maxAddressRPM, maxAddressRPM)
	}
	return rpm, err
}
