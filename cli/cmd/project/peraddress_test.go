package project

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const perAddressFile = "slice \"demo\" {}\nedge {\n  rate_limit = \"30/min\"\n"

// The requests one address may make reach the document in requests per minute, and leave the slice's own rate and its
// shape as they are, also where they are more than that rate.
func TestCompile_TheRequestsOneAddressMayMake(t *testing.T) {
	withCommittedSchema(t)
	plain, err := CompileDriftfile(writeDriftfile(t, perAddressFile+"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Manifest.Slice().Has("edge", "rate_limit_per_address") {
		t.Error("a file that writes none carries one")
	}
	for written, want := range map[string]string{"30/min": "30", "2/s": "120", "120/h": "2", "1/min": "1", "1000/s": "60000", "60000/min": "60000"} {
		c, err := CompileDriftfile(writeDriftfile(t, perAddressFile+"  rate_limit_per_address = \""+written+"\"\n}\n"))
		if err != nil {
			t.Fatalf("%s: %v", written, err)
		}
		got, _ := json.Marshal(c.Manifest.Slice().Get("edge", "rate_limit_per_address"))
		if string(got) != want {
			t.Errorf("%s compiled to %s a minute, want %s", written, got, want)
		}
		if !reflect.DeepEqual(c.Shape, plain.Shape) {
			t.Errorf("%s moved the slice's shape", written)
		}
	}
}

// A rate that does not hold is refused at its line, naming the attribute it was written in.
func TestCompile_RefusesARateForOneAddress(t *testing.T) {
	withCommittedSchema(t)
	for written, want := range map[string]string{
		"5/day":     `"5/day" is not a rate; write it as N/s, N/min or N/h, such as "600/min"`,
		"90/h":      `"90/h" is 1.5 requests per minute, and a slice holds a whole number per minute; write a multiple of 60/h, such as "60/h" or "120/h"`,
		"0/min":     `"0/min" is below one request per minute, the smallest rate a slice holds; the smallest you can write is "1/min" (or "60/h")`,
		"60001/min": `"60001/min" is more than 60000 requests per minute, the most it can be; write "60000/min" or less`,
		"1001/s":    `"1001/s" is more than 60000 requests per minute, the most it can be; write "60000/min" or less`,
	} {
		_, err := CompileDriftfile(writeDriftfile(t, perAddressFile+"  rate_limit_per_address = \""+written+"\"\n}\n"))
		if err == nil || !strings.Contains(err.Error(), "edge.rate_limit_per_address: "+want) || !strings.Contains(err.Error(), ":4") {
			t.Errorf("%s:\n got %v\nwant line 4 and %s", written, err, want)
		}
	}
}
