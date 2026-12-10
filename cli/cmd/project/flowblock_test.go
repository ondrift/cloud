package project

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
)

// A flow is a block of its own, beside a backend's function blocks. These tests hold what
// that means: it compiles to the entry a function does, it is held to its file the way a
// function that named a flow always was, it takes none of what builds and guards code, and
// the spelling it replaced still works and says so.

// blockProject lays out a project whose one backend holds one flow block. body is the
// block's attributes beyond its memory.
func blockProject(t *testing.T, label, body string, files map[string]string) string {
	t.Helper()
	return flowProjectFile(t, `slice "shop" {}

atomic {
  backend "default" {
    flow "`+label+`" {
      memory = "16MiB"
`+body+`
    }
  }
}
`, files)
}

const ordersFileAttr = `      file = "flows/orders.flow.json"`

func blockRefusal(t *testing.T, label, body, flow string) string {
	t.Helper()
	withFlowFormat(t)
	path := blockProject(t, label, body, map[string]string{"flows/orders.flow.json": flow})
	if _, err := CompileDriftfile(path); err != nil {
		return err.Error()
	}
	return ""
}

// ─── it compiles to what a function that names a flow compiles to ────────────

// The two spellings of one flow are one document: the same entry, the same booking, the same
// address in the plan. Everything past the compile, `drift plan`, `drift apply` and the
// platform, sees one kind of slot with a flow file behind it.
func TestCompile_AFlowBlockCompilesToTheEntryOfAFunctionThatNamesItsFlow(t *testing.T) {
	withFlowFormat(t)
	files := map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY"), readsEnv("REGION"))}
	rest := `      memory  = "16MiB"
      secrets = ["STRIPE_KEY"]
      env     = { REGION = "eu" }
      alert "orders-failing" {
        webhook = env("ALERT_HOOK")
      }`
	compile := func(block string) *Compiled {
		t.Helper()
		c, err := CompileDriftfile(flowProjectFile(t, `slice "shop" {}

atomic {
  backend "default" {
`+block+`
  }
}
`, files))
		if err != nil {
			t.Fatalf("the project was refused:\n%v", err)
		}
		return c
	}
	old := compile("    function \"POST /orders\" {\n      flow = \"flows/orders.flow.json\"\n" + rest + "\n    }")
	block := compile("    flow \"POST /orders\" {\n      file = \"flows/orders.flow.json\"\n" + rest + "\n    }")

	wantEntries := FunctionEntries(old.Manifest.Slice())
	gotEntries := FunctionEntries(block.Manifest.Slice())
	if len(gotEntries) != 1 || !reflect.DeepEqual(wantEntries, gotEntries) {
		t.Errorf("the flow block compiled to a different entry:\nflow block: %v\nfunction:   %v", gotEntries, wantEntries)
	}
	if e := gotEntries[0]; e.Str("flow") != "flows/orders.flow.json" || e.Str("handler") != "" {
		t.Errorf("the entry does not name the flow, or names a handler too: %v", e)
	}
	if !reflect.DeepEqual(old.Shape.Atomic.Functions, block.Shape.Atomic.Functions) {
		t.Errorf("the booking differs: %v against %v", block.Shape.Atomic.Functions, old.Shape.Atomic.Functions)
	}
	if !reflect.DeepEqual(old.Addresses, block.Addresses) || block.Addresses["post:orders"] != "flow POST /orders" {
		t.Errorf("the address the plan prints differs: %v against %v", block.Addresses, old.Addresses)
	}
	if !reflect.DeepEqual(old.Alerts, block.Alerts) || len(block.Alerts) != 1 {
		t.Errorf("the alert a flow block declares differs: %v against %v", block.Alerts, old.Alerts)
	}
}

// Each way a flow is started is a block with its label, and a schedule's cron sits on the block.
func TestCompile_AFlowBlockHoldsEveryWayAFlowIsStarted(t *testing.T) {
	withFlowFormat(t)
	for _, tc := range []struct {
		name, label, body, flow, key string
	}{
		{"a web request", "POST /orders", ordersFileAttr, flowDoc(httpTrigger("POST", "")), "post:orders"},
		{"a web request with an address", "GET /orders/:id", ordersFileAttr, flowDoc(httpTrigger("GET", "/:id")), "get:orders/:id"},
		{"a form", "POST /contact", ordersFileAttr, flowDoc(formTrigger()), "post:contact"},
		{"a queue", "QUEUE jobs", ordersFileAttr + "\n      max_retries = 5", flowDoc(queueTrigger("jobs")), "queue:jobs"},
		{"a schedule", "POST /tidy", ordersFileAttr + "\n      cron = \"0 3 * * *\"", flowDoc(cronTrigger("0 3 * * *")), "post:tidy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := blockProject(t, tc.label, tc.body, map[string]string{"flows/orders.flow.json": tc.flow})
			c, err := CompileDriftfile(path)
			if err != nil {
				t.Fatalf("refused:\n%v", err)
			}
			if got := c.Addresses[tc.key]; got != "flow "+tc.label {
				t.Errorf("the plan prints %q for %s, want %q", got, tc.key, "flow "+tc.label)
			}
		})
	}
}

// ─── it is held to its file ──────────────────────────────────────────────────

// A flow block says which block is at fault, and the messages call the block a flow and the
// file a flow file, so neither is mistaken for the other.
func TestCompile_AFlowBlockIsHeldToItsFile(t *testing.T) {
	for _, tc := range []struct {
		name, label, body, flow string
		want                    []string
	}{
		{"a label whose method is not the step's", "GET /orders", ordersFileAttr, flowDoc(httpTrigger("POST", "")),
			[]string{`flow "GET /orders"`, "the flow file flows/orders.flow.json", "answers POST", "the label says GET", `Label it "POST /orders"`}},
		{"a secret it reads and does not declare", "POST /orders", ordersFileAttr, flowDoc(httpTrigger("POST", ""), readsSecret("STRIPE_KEY")),
			[]string{`flow "POST /orders"`, `"STRIPE_KEY"`, "which the flow does not declare", "add it to the flow's secrets"}},
		{"a variable it reads and does not declare", "POST /orders", ordersFileAttr, flowDoc(httpTrigger("POST", ""), readsEnv("REGION")),
			[]string{`flow "POST /orders"`, `"REGION"`, "which the flow does not declare", "the flow's env"}},
		{"a schedule beside a web request", "POST /orders", ordersFileAttr + "\n      cron = \"0 3 * * *\"", flowDoc(httpTrigger("POST", "")),
			[]string{`flow "POST /orders"`, `the declaration sets the schedule "0 3 * * *"`, "separate schedule flow"}},
		{"a schedule with no cron", "POST /tidy", ordersFileAttr, flowDoc(cronTrigger("0 3 * * *")),
			[]string{`flow "POST /tidy"`, "the declaration sets none", `cron = "0 3 * * *"`}},
		{"a file that is not a flow", "POST /orders", ordersFileAttr, `{"v":1,"nodes":"none","edges":[]}`,
			[]string{`flow "POST /orders"`, "the flow file flows/orders.flow.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := blockRefusal(t, tc.label, tc.body, tc.flow)
			if got == "" {
				t.Fatal("the flow block was accepted")
			}
			mustContain(t, got, tc.want...)
			if strings.Contains(got, `function "`) {
				t.Errorf("a flow block was called a function:\n%s", got)
			}
		})
	}
}

// A flow block names its file, and one that does not is refused with the line to write.
func TestCompile_AFlowBlockNamesItsFile(t *testing.T) {
	got := blockRefusal(t, "POST /orders", "", flowDoc(httpTrigger("POST", "")))
	mustContain(t, got, `flow "POST /orders"`, "names the file its steps are in", `file = "flows/orders.flow.json"`)

	withFlowFormat(t)
	path := blockProject(t, "POST /orders", `      file = "flows/orders.flow.json"`, nil)
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a flow block whose file is not there was accepted")
	}
	mustContain(t, err.Error(), `flow "POST /orders"`, "flows/orders.flow.json")
}

// What builds, answers or guards code is the platform's to derive for a flow, so a flow
// block refuses it, and says why.
func TestCompile_AFlowBlockTakesNoneOfWhatBuildsOrGuardsCode(t *testing.T) {
	for _, tc := range []struct {
		name, attr string
		want       []string
	}{
		{"a handler", `      handler = "PostOrders"`, []string{"a flow takes no handler", "its steps are in its file"}},
		{"a folder", `      dir = "orders"`, []string{"a flow takes no dir", "no source folder"}},
		{"a stream", `      stream = "sse"`, []string{"a flow takes no stream"}},
		{"a response", `      response = "raw"`, []string{"a flow takes no response"}},
		{"concurrent", `      concurrent = false`, []string{"a flow takes no concurrent", "Node function"}},
		{"an auth block", "      auth {\n        api_key = env(\"ORDERS_KEY\")\n      }", []string{"a flow takes no auth block"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := blockRefusal(t, "POST /orders", ordersFileAttr+"\n"+tc.attr, flowDoc(httpTrigger("POST", "")))
			if got == "" {
				t.Fatal("the flow block was accepted")
			}
			mustContain(t, got, append([]string{`flow "POST /orders"`}, tc.want...)...)
		})
	}
}

// A flow is an unknown block nowhere it could be misread: inside a function it is not a
// block, and an attribute a flow does not have is the format's own refusal.
func TestCompile_AFlowBlockHasNoHandlerFlowOrOtherFunctionAttribute(t *testing.T) {
	withFlowFormat(t)
	path := blockProject(t, "POST /orders", ordersFileAttr+"\n      flow = \"flows/orders.flow.json\"", map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("a flow block with a flow attribute was accepted")
	}
	mustContain(t, err.Error(), "flow")
}

// ─── how it sits in a backend ────────────────────────────────────────────────

// A function and a flow are two slots on one trigger when their labels agree, which is the
// refusal a pair of functions already gets.
func TestCompile_AFunctionAndAFlowOnOneTriggerAreRefused(t *testing.T) {
	withFlowFormat(t)
	path := flowProjectFile(t, `slice "shop" {}

atomic {
  backend "default" {
    function "POST /orders" {
      handler = "PostOrders"
      memory  = "16MiB"
    }
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
  }
}
`, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", "")), "atomic/orders.go": "package main\n"})
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("two slots on POST /orders were accepted")
	}
	mustContain(t, err.Error(), `"post:orders" is declared 2 times`)
}

// A backend that holds flows alone holds no source, so it needs no folder; one with a
// function in it still needs its own.
func TestCompile_ABackendOfFlowBlocksNeedsNoFolder(t *testing.T) {
	withFlowFormat(t)
	flows := flowProjectFile(t, `slice "shop" {}

atomic {
  backend "automations" {
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
  }
}
`, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	if _, err := CompileDriftfile(flows); err != nil {
		t.Errorf("a backend of flows alone was refused for want of a folder:\n%v", err)
	}

	mixed := flowProjectFile(t, `slice "shop" {}

atomic {
  backend "automations" {
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "16MiB"
    }
    function "GET /hello" {
      handler = "GetHello"
      memory  = "16MiB"
    }
  }
}
`, map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))})
	_, err := CompileDriftfile(mixed)
	if err == nil {
		t.Fatal("a backend with a function and no folder was accepted")
	}
	mustContain(t, err.Error(), "automations")
}

// A flow books a slot like any function: the free slice grants five, and six flows do not
// fit it, though they are a slice a person can pay for.
func TestCompile_AFlowBlockBooksASlot(t *testing.T) {
	withFlowFormat(t)
	var blocks strings.Builder
	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		blocks.WriteString("    flow \"POST /" + name + "\" {\n      file = \"flows/" + name + ".flow.json\"\n      memory = \"16MiB\"\n    }\n")
		files["flows/"+name+".flow.json"] = flowDoc(httpTrigger("POST", ""))
	}
	c, err := CompileDriftfile(flowProjectFile(t, "slice \"shop\" {}\n\natomic {\n  backend \"default\" {\n"+blocks.String()+"  }\n}\n", files))
	if err != nil {
		t.Fatalf("six flows were refused:\n%v", err)
	}
	if got := len(c.Shape.Atomic.Functions); got != 6 {
		t.Errorf("the shape books %d slots, want 6", got)
	}
	if c.FitsFree || c.FreeMisfit == nil {
		t.Fatalf("six flows fit the free slice: %v", c.FreeMisfit)
	}
	mustContain(t, c.FreeMisfit.Error(), "6 functions and workers", "the free slice grants 5")
}

// A backend with nothing in it books nothing, and the refusal names every kind it could hold.
func TestCompile_ABackendWithNothingInItIsRefused(t *testing.T) {
	path := flowProjectFile(t, "slice \"shop\" {}\n\natomic {\n  backend \"default\" {\n  }\n}\n", nil)
	withFlowFormat(t)
	_, err := CompileDriftfile(path)
	if err == nil {
		t.Fatal("an empty backend was accepted")
	}
	mustContain(t, err.Error(), "no function, no flow and no worker")
}

// ─── the first spelling still works, and says once what to write ─────────────

func TestCompile_AFunctionThatNamesAFlowIsDeprecatedNotRefused(t *testing.T) {
	withFlowFormat(t)
	c, err := CompileDriftfile(flowProject(t, "POST /orders", "      flow = \"flows/orders.flow.json\"", map[string]string{"flows/orders.flow.json": flowDoc(httpTrigger("POST", ""))}))
	if err != nil {
		t.Fatalf("the first spelling of a flow was refused:\n%v", err)
	}
	if c.Addresses["post:orders"] != "flow POST /orders" {
		t.Errorf("the plan prints %q", c.Addresses["post:orders"])
	}
	found := false
	for _, d := range common.Deprecations() {
		if d.Old == flowOnAFunction.Old {
			found = true
		}
	}
	if !found {
		t.Error("the first spelling of a flow is accepted without being declared deprecated")
	}
	notice := flowOnAFunction.Notice()
	mustContain(t, notice, "deprecated", "will be removed after", `flow "POST /orders" { file = "flows/orders.flow.json" memory = "16MiB" }`)
}

// A function names a handler or a flow block is written, and the refusal for both says where
// the flow goes.
func TestCompile_AFunctionWithNeitherAHandlerNorAFlowPointsAtTheFlowBlock(t *testing.T) {
	withFlowFormat(t)
	_, err := CompileDriftfile(flowProject(t, "POST /orders", "", nil))
	if err == nil {
		t.Fatal("a function that names nothing was accepted")
	}
	mustContain(t, err.Error(), `function "POST /orders"`, `handler = "PostRPC"`, "flow block", `flow "POST /orders" { file = "flows/orders.flow.json"`)
}

// ─── the rest of the CLI reads the block ─────────────────────────────────────

// `drift size` rewrites the memory of a flow as it does a function's, under the address the
// plan prints.
func TestSize_RewritesTheMemoryOfAFlowBlock(t *testing.T) {
	src := []byte(`slice "shop" {}

atomic {
  backend "default" {
    flow "POST /orders" {
      file   = "flows/orders.flow.json"
      memory = "64MiB"
    }
  }
}
`)
	res, err := ResizeDriftfile(src, []sizingRow{{Function: "post:orders", Measurements: 200, PeakBytes: 9 * mib, BookedBytes: 64 * mib, Recommended: 16 * mib}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 1 || res.Changes[0].Address != "flow POST /orders" {
		t.Fatalf("changes = %+v, want one, at the flow", res.Changes)
	}
	out := string(res.Output)
	mustContain(t, out, `file   = "flows/orders.flow.json"`, `memory = "16MiB"`)
	if strings.Contains(out, "64MiB") {
		t.Errorf("the flow's memory was not changed:\n%s", out)
	}
}

// The format `drift file explain` prints has the block, with the file it needs and none of
// what a flow cannot take.
func TestFormat_DescribesTheFlowBlock(t *testing.T) {
	f := DriftfileFormat()
	b, _, _ := f.Find("atomic.backend.flow")
	if b == nil || b.Name != "flow" || len(b.Labels) != 1 || b.Labels[0] != "trigger" {
		t.Fatalf("atomic.backend.flow: %+v", b)
	}
	have := map[string]bool{}
	for _, a := range b.Attrs {
		have[a.Name] = true
	}
	for _, want := range []string{"file", "memory", "cron", "poll", "max_retries", "env", "secrets"} {
		if !have[want] {
			t.Errorf("a flow block takes %s, and the format does not say so", want)
		}
	}
	for _, not := range []string{"handler", "flow", "dir", "stream", "response", "concurrent"} {
		if have[not] {
			t.Errorf("a flow block takes no %s, and the format says it does", not)
		}
	}
	for _, c := range b.Blocks {
		if c.Name == "auth" {
			t.Error("a flow block takes no auth block, and the format says it does")
		}
	}
}
