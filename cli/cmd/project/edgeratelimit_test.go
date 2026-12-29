package project

import (
	"strings"
	"testing"
)

// edgeManifest is a manifest for calling one key's plan section directly.
func edgeManifest(edge map[string]any) *Manifest {
	return &Manifest{slice: Node{"slice": "demo", "edge": edge}}
}

func TestRateLimitRPM(t *testing.T) {
	for _, c := range []struct {
		in   any
		want int
	}{
		{"10/s", 600},
		{"600/min", 600},
		{"1/min", 1},
		{"60/h", 1},
		{"120/h", 2},
		{"7200/h", 120},
	} {
		got, err := rateLimitRPM("edge.rate_limit", c.in)
		if err != nil || got != c.want {
			t.Errorf("rateLimitRPM(%v) = %d, %v; want %d", c.in, got, err, c.want)
		}
	}

	for _, c := range []struct {
		in   any
		want []string
	}{
		{"30/h", []string{`"30/h" is below one request per minute`, `"1/min" (or "60/h")`}},
		{"0/min", []string{`"0/min" is below one request per minute`}},
		{"0/s", []string{`"0/s" is below one request per minute`}},
		{"90/h", []string{`"90/h" is 1.5 requests per minute`, `"60/h"`, `"120/h"`}},
		{"600", []string{`"600" is not a rate`, "N/s, N/min or N/h"}},
		{"10/day", []string{`"10/day" is not a rate`}},
		{600, []string{"600 is not a rate"}},
		{"99999999999999999999/s", []string{"is too large"}},
	} {
		_, err := rateLimitRPM("edge.rate_limit", c.in)
		if err == nil {
			t.Errorf("rateLimitRPM(%v) was accepted", c.in)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("rateLimitRPM(%v) = %q, want it to say %q", c.in, err, w)
			}
		}
	}
}
