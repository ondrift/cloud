package project

// format.go — the Driftfile format, described: every block, its labels, and
// every attribute, with what each means. `drift file explain` prints it.
//
// # The structure is read, the prose is written
//
// Which blocks exist, what labels they take and which attributes they hold is
// read from the structs driftfile.go decodes into, by their `hcl` tags, so
// what explain prints is exactly what the reader accepts. Only the prose is
// written here, keyed by the block's or attribute's path ("backend.function",
// "backend.function.memory"). TestFormat_DescribesEveryBlockAndAttribute holds the
// two together: a block or attribute with no description, or a description of
// nothing, fails it.

import (
	"reflect"
	"strings"
)

// FormatBlock is one block of the Driftfile format.
type FormatBlock struct {
	// Name is the block's type, "function"; "" for the file itself.
	Name string
	// Path is where it sits, "backend.function"; "" for the file itself.
	Path string
	// Labels are what the block's labels mean, in order: ["trigger"].
	Labels []string
	Doc    string
	Attrs  []FormatAttr
	Blocks []FormatBlock
}

// FormatAttr is one attribute of a block.
type FormatAttr struct {
	Name, Type, Doc string
	Required        bool
}

// DriftfileFormat is the whole format, from the file down.
func DriftfileFormat() FormatBlock {
	return formatOf(reflect.TypeOf(dfFile{}), "", "")
}

func formatOf(t reflect.Type, name, path string) FormatBlock {
	b := FormatBlock{Name: name, Path: path, Doc: formatDocs[path].doc}
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Tag.Get("format") == "-" {
			continue // read only to be refused, so not part of the format
		}
		parts := strings.Split(t.Field(i).Tag.Get("hcl"), ",")
		if len(parts) != 2 || parts[0] == "" {
			continue // the def_range and label_range fields
		}
		key, kind := parts[0], parts[1]
		child := key
		if path != "" {
			child = path + "." + key
		}
		switch kind {
		case "label":
			b.Labels = append(b.Labels, key)
		case "optional":
			d := formatDocs[child]
			b.Attrs = append(b.Attrs, FormatAttr{Name: key, Type: d.typ, Doc: d.doc, Required: d.required})
		case "block":
			b.Blocks = append(b.Blocks, formatOf(t.Field(i).Type.Elem(), key, child))
		}
	}
	return b
}

// Find is the block or attribute at a dotted path, and the block it is in.
// An attribute comes back as a block holding only it.
func (b FormatBlock) Find(path string) (found *FormatBlock, attr *FormatAttr, parent *FormatBlock) {
	if path == "" {
		return &b, nil, nil
	}
	cur := b
	parts := strings.Split(path, ".")
	for i, part := range parts {
		next := -1
		for j, child := range cur.Blocks {
			if child.Name == part {
				next = j
			}
		}
		if next >= 0 {
			if i == len(parts)-1 {
				p := cur
				return &cur.Blocks[next], nil, &p
			}
			cur = cur.Blocks[next]
			continue
		}
		if i == len(parts)-1 {
			for j, a := range cur.Attrs {
				if a.Name == part {
					p := cur
					return nil, &cur.Attrs[j], &p
				}
			}
		}
		p := cur
		return nil, nil, &p
	}
	return nil, nil, nil
}

type formatDoc struct {
	typ      string
	doc      string
	required bool
}

// The types an attribute is written in.
const (
	tString   = "string"
	tSize     = `size ("32MiB": whole KiB, MiB or GiB)`
	tDuration = `duration ("30s", "24h", "7d")`
	tNumber   = "number"
	tBool     = "bool"
	tList     = "list of string"
	tMap      = "map of string"
	tRef      = `env("NAME")`
	tAny      = "string, number, bool, list or map"
)

// formatDocs is the prose of every block and attribute, by path.
var formatDocs = map[string]formatDoc{
	"": {doc: "A Driftfile declares one slice: what runs on it and its shape. Every booking sits beside " +
		"what it books and every storage size beside what it sizes, so the file is the whole of what " +
		"the slice is and costs. `drift plan` shows what applying it would change; `drift apply` applies it."},

	"slice": {doc: "The slice this file declares, by name: 1 to 32 lowercase letters, digits and hyphens. " +
		"`drift apply` creates it when it does not exist, and resizes it to this file's shape when it does."},
	"slice.labels": {typ: tMap, doc: "Your own labels for the slice, `team = \"backend\"`. They change no limit " +
		"and no price, `drift slice list` shows them, and a snapshot carries them."},
	"slice.limits": {doc: "The slice-wide part of the shape: everything a slice has that no single block in " +
		"this file owns. A limit left out is 0, which the platform enforces as the free slice's figure."},
	"slice.limits.requests_per_minute": {typ: tNumber, doc: "Requests a minute across the whole slice; more is " +
		"answered 429. The same limit as edge.rate_limit: write it in one place."},
	"slice.limits.timeout":          {typ: tDuration, doc: "Wall-clock time an invocation may run before it is killed."},
	"slice.limits.log_retention":    {typ: tDuration, doc: "How long invocation logs are kept, in whole hours."},
	"slice.limits.deploy_history":   {typ: tNumber, doc: "Past deploys kept per slot, for `drift atomic rollback`."},
	"slice.limits.backup_retention": {typ: tDuration, doc: "How long Backbone backups are kept, in whole days. Shortening it deletes the older backups on the next nightly run."},
	"slice.limits.scheduled_jobs": {typ: tNumber, doc: "Scheduled jobs the slice may run. Defaults to the " +
		"number of functions with a cron, the fewest that runs them."},
	"slice.limits.atomic_storage":       {typ: tSize, doc: "Disk across every deployed slot: its code and vendored dependencies."},
	"slice.limits.canvas_storage":       {typ: tSize, doc: "Storage across every site the slice serves."},
	"slice.limits.realtime_connections": {typ: tNumber, doc: "Live Realtime connections held at once; 0 turns Realtime off."},
	"slice.limits.secrets":              {typ: tNumber, doc: "Secrets the slice may hold."},
	"slice.limits.secret_size":          {typ: tSize, doc: "Largest value one secret may hold."},
	"slice.limits.locks":                {typ: tNumber, doc: "Backbone locks held at once."},
	"slice.limits.blob_object_size":     {typ: tSize, doc: "Largest single object a bucket accepts."},
	"slice.limits.queue_depth":          {typ: tNumber, doc: "Messages a queue holds when its own block states no depth."},
	"slice.limits.vault_entry_size":     {typ: tSize, doc: "Largest value one Deed Vault entry may hold."},
	"slice.limits.vault_entries":        {typ: tNumber, doc: "Deed Vault entries one identity may hold."},
	"slice.limits.pocket_record_size":   {typ: tSize, doc: "Largest record a Deed Pocket accepts."},

	"atomic": {doc: "The Atomic pillar: every backend the slice runs, and the functions, flows and workers each one " +
		"declares. A slice has one atomic block; a file without one runs no Atomic code."},
	"atomic.backend": {doc: "A folder of one language's source and its one dependency manifest. \"default\" is " +
		"./atomic itself; any other name is ./atomic/<name>. Each function and worker is declared inside the " +
		"backend its handler lives in. A flow has no handler, so it is declared inside any backend, and a " +
		"backend that holds only flows needs no folder."},
	"atomic.backend.dir": {typ: tString, doc: "The backend's folder, relative to the Driftfile, when it is not the default one."},
	"atomic.backend.function": {doc: "A Function answers one call with one result. It is labelled with its trigger: an HTTP " +
		"method and route, \"POST /rpc\", or QUEUE and the queue it drains, \"QUEUE orders\". Its booking key is " +
		"the method and route, unique across the slice."},
	"atomic.backend.function.handler": {typ: tString, doc: "The callable in the backend's source that " +
		"serves it: `PostRPC`, `handle_order`, `createBoard`. A function names this and nothing else: a function " +
		"built from steps is a flow block."},
	"atomic.backend.function.memory": {typ: tSize, required: true, doc: "The memory it books, from 8MiB to 256MiB (16MiB in " +
		"a compiled language). It is the function's own pool and what it is billed at; `drift size` rewrites it " +
		"from what the slice measured."},
	"atomic.backend.function.response": {typ: tString, doc: `How replies are written: "envelope" (the default, ` +
		`{status, message, payload}), "json" for the payload as the whole body, or "raw" for bytes.`},
	"atomic.backend.function.concurrent": {typ: tBool, doc: "Whether the handler is safe to run in parallel. true lets one " +
		"warm process serve many calls at once; how many is the slice's to decide."},
	"atomic.backend.function.stream": {typ: tString, doc: `Hold the connection open: "sse" for Server-Sent Events, ` +
		`"ws" for WebSocket.`},
	"atomic.backend.function.cron": {typ: tString, doc: "A five-field cron expression that also runs the function on a " +
		"schedule. An HTTP function with a cron stays callable over HTTP."},
	"atomic.backend.function.poll": {typ: tString, doc: `How often the slice looks in the queue this function drains, as a duration ` +
		`from "50ms" to "60s". Only on a function labelled QUEUE. Left out, every 500ms.`},
	"atomic.backend.function.max_retries": {typ: tNumber, doc: "How many times a message that makes this function fail is delivered " +
		"again before it is parked in the dead-letter queue, from 1 to 100. Only on a function labelled QUEUE. Left out, 3."},
	"atomic.backend.function.env": {typ: tMap, doc: "Plain configuration injected into its environment. Not for " +
		"credentials: those are secret blocks, named in `secrets`."},
	"atomic.backend.function.secrets": {typ: tList, doc: "The secrets this function may read. One the list does not name is " +
		"unreachable from it, though the slice holds it."},
	"atomic.backend.function.dir": {typ: tString, doc: "The folder its handler is in, when it is not its backend's."},
	"atomic.backend.function.alert": {doc: "A condition the slice watches on this function, and the webhook it tells when it " +
		"holds. The label is its name, unique across the slice. `drift plan` shows alerts added, changed and removed, " +
		"and an alert the file does not name is deleted on apply after the question."},
	"atomic.backend.function.alert.on": {typ: tString, doc: `What fires it. "errors" is the one condition: the function failed ` +
		`threshold times within window. Left out, "errors".`},
	"atomic.backend.function.alert.threshold": {typ: tNumber, doc: "How many failures within the window fire it, at least 1. " +
		"Left out, 1."},
	"atomic.backend.function.alert.window": {typ: tString, doc: `The evaluation window, such as "5m" or "1h", at least ` +
		`"1m". Left out, "5m".`},
	"atomic.backend.function.alert.webhook": {typ: tRef, required: true, doc: "The environment variable holding the " +
		"http(s) URL the slice posts to when the alert fires and again when it resolves. Write-only: the URL " +
		"carries the credential its endpoint needs, so it is never in the file or the plan."},
	"atomic.backend.function.auth": {doc: "An API key gate: the function answers only a caller presenting the key."},
	"atomic.backend.function.auth.api_key": {typ: tRef, required: true, doc: "The environment variable the key is read " +
		"from. Written env(\"NAME\") and nothing else, so the file never holds the key."},
	"atomic.backend.flow": {doc: "A Flow is a function built from steps instead of code: a file of flows/ that one step " +
		"starts and the steps after it carry out. It is labelled with its trigger exactly as a function is, an HTTP " +
		"method and route, \"POST /orders\", or QUEUE and the queue it drains, \"QUEUE orders\", and the label must " +
		"agree with the step that starts the flow. The platform runs it, so a flow has no handler, no folder, and none " +
		"of dir, stream, response, concurrent and auth. Its booking key is the method and route, unique across the " +
		"slice, as a function's is. `drift flow new` writes one, and `drift flow check` checks it."},
	"atomic.backend.flow.file": {typ: tString, required: true, doc: "The flow's file: its path, relative to the " +
		"Driftfile, a file of flows/ such as `flows/orders.flow.json`. The file's first step says how the flow is " +
		"started, and the flow declares every secret and variable the file reads."},
	"atomic.backend.flow.memory": {typ: tSize, required: true, doc: "The memory it books, from 8MiB to 256MiB. It is " +
		"the flow's own pool and what it is billed at; `drift size` rewrites it from what the slice measured."},
	"atomic.backend.flow.cron": {typ: tString, doc: "A five-field cron expression, for a flow whose first step is a " +
		"schedule and equal to the step's own. A flow started any other way takes none."},
	"atomic.backend.flow.poll": {typ: tString, doc: `How often the slice looks in the queue this flow drains, as a duration ` +
		`from "50ms" to "60s". Only on a flow labelled QUEUE. Left out, every 500ms.`},
	"atomic.backend.flow.max_retries": {typ: tNumber, doc: "How many times a message that makes this flow fail is delivered " +
		"again before it is parked in the dead-letter queue, from 1 to 100. Only on a flow labelled QUEUE. Left out, 3."},
	"atomic.backend.flow.env": {typ: tMap, doc: "Plain configuration injected into its environment, and every variable " +
		"the file reads. Not for credentials: those are secret blocks, named in `secrets`."},
	"atomic.backend.flow.secrets": {typ: tList, doc: "The secrets this flow may read, and every secret the file reads. " +
		"One the list does not name is unreachable from it, though the slice holds it."},
	"atomic.backend.flow.alert": {doc: "A condition the slice watches on this flow, and the webhook it tells when it " +
		"holds. The label is its name, unique across the slice, as an alert on a function is."},
	"atomic.backend.flow.alert.on": {typ: tString, doc: `What fires it. "errors" is the one condition: the flow failed ` +
		`threshold times within window. Left out, "errors".`},
	"atomic.backend.flow.alert.threshold": {typ: tNumber, doc: "How many failures within the window fire it, at least 1. " +
		"Left out, 1."},
	"atomic.backend.flow.alert.window": {typ: tString, doc: `The evaluation window, such as "5m" or "1h", at least ` +
		`"1m". Left out, "5m".`},
	"atomic.backend.flow.alert.webhook": {typ: tRef, required: true, doc: "The environment variable holding the " +
		"http(s) URL the slice posts to when the alert fires and again when it resolves. Write-only: the URL " +
		"carries the credential its endpoint needs, so it is never in the file or the plan."},
	"atomic.backend.worker": {doc: "A Worker is a long-running process: the slice keeps exactly one running, starts it on " +
		"every deploy and restarts it when it exits. Workers run Go. Its booking key is worker:<name>."},
	"atomic.backend.worker.handler": {typ: tString, required: true, doc: "The callable it runs, " +
		"`func Name(ctx context.Context) error`."},
	"atomic.backend.worker.memory": {typ: tSize, required: true, doc: "The memory it books: 16MiB or more, since a " +
		"worker runs Go. What it is billed at."},
	"atomic.backend.worker.env":     {typ: tMap, doc: "Plain configuration injected into its environment."},
	"atomic.backend.worker.secrets": {typ: tList, doc: "The secrets this worker may read."},
	"atomic.backend.worker.dir":     {typ: tString, doc: "The folder its handler is in, when it is not its backend's."},

	"backbone": {doc: "The Backbone pillar: every database, collection, bucket, queue, cache entry and secret " +
		"the slice holds. A slice has one backbone block; a file without one holds no Backbone primitive."},
	"backbone.sql": {doc: "A SQLite database, reached as drift.SQL(\"name\")."},
	"backbone.sql.size": {typ: tSize, required: true, doc: "The database's storage: the enforced limit and what it is " +
		"billed at."},
	"backbone.sql.schema": {typ: tString, doc: "A file of idempotent DDL, applied on every deploy before the migrations."},
	"backbone.sql.migrations": {typ: tString, doc: "A folder of numbered migrations, `0001_create_users.sql`, each " +
		"applied once, in order."},
	"backbone.sql.seed": {typ: tString, doc: "A SQL file run after the migrations while the database holds no data."},

	"backbone.nosql": {doc: "A NoSQL document collection."},
	"backbone.nosql.size": {typ: tSize, required: true, doc: "The collection's storage: the enforced limit and what it " +
		"is billed at. A write past it is refused."},
	"backbone.nosql.seed": {typ: tString, doc: "A JSONL file, one document per line, each with an _id, upserted on deploy."},
	"backbone.nosql.ttl":  {typ: tDuration, doc: "How long a document lives after its last write."},
	"backbone.nosql.unique": {typ: tList, doc: "Fields whose values must be unique in the collection; a write that " +
		"repeats one is refused."},

	"backbone.blobs":      {doc: "A bucket in the slice's blob store."},
	"backbone.blobs.size": {typ: tSize, required: true, doc: "The bucket's storage: the enforced limit and what it is billed at."},

	"backbone.queue": {doc: "A FIFO queue. A function labelled QUEUE <name> drains it."},
	"backbone.queue.depth": {typ: tNumber, doc: "Messages it holds before producers are throttled. Left out, the " +
		"slice's queue_depth."},

	"backbone.cache":       {doc: "A cache entry, by key, written on every deploy."},
	"backbone.cache.file":  {typ: tString, doc: "A file whose contents are the value."},
	"backbone.cache.value": {typ: tString, doc: "The value itself."},
	"backbone.cache.ttl":   {typ: tNumber, doc: "Seconds the entry lives."},

	"backbone.secret": {doc: "A secret the slice holds, named like an environment variable: STRIPE_KEY. A function or " +
		"worker reads it only when its `secrets` names it."},
	"backbone.secret.value": {typ: tRef, required: true, doc: "The environment variable its value is read from at " +
		"apply. Written env(\"NAME\") and nothing else, so the file never holds a credential."},

	"backbone.realtime": {doc: "Realtime, the WebSocket pub/sub of the slice. A backbone block has one realtime " +
		"block; a file without one opens no channel to visitors."},
	"backbone.realtime.client_channels": {typ: tList, doc: "The channels a visitor's browser may publish to, the whole " +
		"list: a channel name (\"chat\"), a prefix ending in * (\"room:*\"), or \"*\" for every channel. A frame " +
		"a client sends on any other channel is dropped and never reaches the room. A function always may publish; " +
		"this governs clients only. Empty closes every channel; at most 64 entries."},

	"canvas": {doc: "The Canvas pillar: every static site the slice serves. A slice has one canvas block; a " +
		"file without one serves no site."},
	"canvas.site":     {doc: "A static site, labelled with the path it is served at: \"/\" for the root."},
	"canvas.site.dir": {typ: tString, required: true, doc: "The folder it serves, relative to the Driftfile."},
	"canvas.site.headers": {doc: "Headers sent with the site's pages, labelled with where: \"*\" for the whole site, or " +
		"a path in it such as \"/drafts\" and everything beneath it. It takes three, each a string: " +
		"Strict-Transport-Security (\"max-age=31536000\"), X-Robots-Tag (\"noindex\") and Cache-Control (\"no-store\"). " +
		"The most specific path that sets a header decides it, and at most 32 paths may be named."},

	"edge": {doc: "What can reach the slice, and what it can reach. An attribute or block left out leaves " +
		"that part of the slice as it is, except rate_limit_per_address."},
	"edge.rate_limit": {typ: tString, doc: `Requests across the slice per window, "100/s", "6000/min". The ` +
		`same limit as limits.requests_per_minute: write it in one place.`},
	"edge.rate_limit_per_address": {typ: tString, doc: `Requests one visitor's address may make per window, ` +
		`"30/min", "2/s", at most "60000/min". People behind one address, such as an office, share it. A request ` +
		`over it is answered 429 and takes nothing from the slice's own rate. Left out, there is no such limit, ` +
		`and one the slice has is removed.`},
	"edge.links": {typ: tList, doc: "Your other slices this one may call and front. When written, it is the " +
		"whole list."},
	"edge.allow": {typ: tList, doc: "Inbound CIDRs. When it names any, only those addresses reach the slice; " +
		"empty admits everyone."},
	"edge.hosts": {typ: tMap, doc: "Hosts this slice fronts for slices it links: host = slice. Each host is " +
		"a verified domain of this slice."},
	"edge.egress": {doc: "Where the slice may call out to. No egress block at all leaves the slice open to any " +
		"public host; a block that names hosts without a mode is an allowlist of them."},
	"edge.egress.mode": {typ: tString, doc: `"open" for any public host on every port, or "allowlist" for the ` +
		`hosts listed and no other. Left out of a block that names hosts, the mode is "allowlist"; the ` +
		`default "open" belongs to a slice with no egress block at all.`},
	"edge.egress.hosts": {typ: tList, doc: "The hosts an allowlist admits, \"host\" or \"host:port\". A bare " +
		"host admits every port on it; there is no default port."},
	"edge.domain": {doc: "A custom hostname the slice answers on, proved yours by a DNS TXT record before it " +
		"routes."},
	"edge.domain.wildcard": {typ: tBool, doc: "Route every subdomain of the host to this slice as well."},
	"edge.site_auth":       {doc: "A password gate in front of the slice's sites, or the part of them `paths` names. Its functions are not gated."},
	"edge.site_auth.realm": {typ: tString, doc: "The realm the browser shows when it asks for the password."},
	"edge.site_auth.paths": {typ: tList, required: true, doc: `The Canvas paths the gate covers: ["*"] for the ` +
		`whole site, or absolute paths, each covering itself and everything beneath it ("/admin" gates /admin and ` +
		`/admin/users/1, not /administrator). A path outside the list is served without a password.`},
	"edge.site_auth.user": {doc: "One user the gate admits."},
	"edge.site_auth.user.password": {typ: tRef, required: true, doc: "The environment variable the password " +
		"is read from. Written env(\"NAME\") and nothing else."},

	"variable": {doc: "A value the file reads as var.<name>, so one figure can differ per environment."},
	"variable.default": {typ: tAny, doc: "Its value when the environment being planned sets none. A variable " +
		"with no default must be set by every environment that is planned."},

	"environment": {doc: "Another slice from the same file: `drift plan <name>` and `drift apply <name>` " +
		"work on it. Its slice is <slice>-<name> unless it names one; \"prod\" and \"production\" are " +
		"the slice itself."},
	"environment.slice": {typ: tString, doc: "The slice this environment is applied to."},
	"environment.vars":  {typ: tMap, doc: "The variables it sets, by name."},

	"hook": {doc: "A local command run around `drift apply`, labelled with when: \"pre_deploy\" before " +
		"anything is sent, \"post_deploy\" once the slice is live."},
	"hook.run": {typ: tString, required: true, doc: "The shell command."},
}
