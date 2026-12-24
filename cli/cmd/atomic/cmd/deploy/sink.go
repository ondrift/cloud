package atomic_cmd

// sink.go — the destination of a built Atomic function.
//
// The build paths (DeployFolder / DeployGoBackend / DeployInterpretedBackend)
// all funnel through sendSourceToOperator, which hands the artifact to the
// active SlotSink: the operator upload (operatorSink, in deploy.go), or a
// test's stand-in.

// FuncArtifact is one built function ready to be placed: its metadata plus the
// build output (SourcePath = a native `app` binary, or an interpreted tar.gz of
// the slot contents) and the optional user-source archive.
type FuncArtifact struct {
	Name, Method, Language, Auth, Backend, Stream string
	// Response is the declared reply shape: "", "envelope", "json" or "raw".
	Response string
	Secrets  []string
	// Env is declared plain configuration, kept apart from Secrets so a reader
	// of a Driftfile diff can still tell which functions gained a credential —
	// which is the property `secrets:` is meant to advertise and the reason
	// these are two fields rather than one. See FunctionSpec.Env, hurdles/011.
	Env map[string]string
	// Concurrent is whether the Function was declared concurrent, in either
	// spelling. Both sinks write `concurrent` only when it is true.
	Concurrent bool
	// Probe says the resolved SDK this build linked or vendored answers the
	// start probe (DRIFT_INVOKE=probe1): Go from the linked genmain, an
	// interpreted language from the vendored or installed SDK file's version
	// constant. operatorSink declares `probe: 1` only when this is true, so a
	// platform that checks a new version before replacing the running one
	// never asks an SDK that predates the probe to answer it.
	Probe          bool
	Triggers       []TriggerSpec
	Digest         string
	SourcePath     string
	UserSourcePath string
	// SourceModule and EntryFunc are what the SLICE needs to generate this
	// function's entry-point wrapper itself (#PLATFORM-CORE-OPERATOR-5JPT4H):
	// the user's module as their language imports it, and the annotated callable
	// inside it.
	//
	// The CLI still generates the wrapper today, so these are additional rather
	// than a replacement. They matter for a snapshot RESTORE, which redeploys the
	// user's original source — an archive that deliberately contains no
	// Drift-generated files, and therefore no wrapper. Recording them lets the
	// runtime rebuild it instead of the restore failing.
	//
	// Empty for compiled languages: their entry point is a built binary, which
	// the runtime cannot produce and the client must supply.
	SourceModule string
	EntryFunc    string
	// Kind is "flow" for a function whose program is a flow file: SourcePath is
	// then a tar.gz holding exactly flow.json, UserSourcePath one holding exactly
	// flows/<name>.flow.json, and FlowFormat is the file's own `v`. Empty is code,
	// and a function that is code is sent no flow key at all.
	Kind       string
	FlowFormat int
}

// SlotSink consumes a built function: the operator upload, or a test's stand-in.
type SlotSink func(FuncArtifact) error

var slotSink SlotSink = operatorSink

// Capture runs build with every function it ships handed to keep instead of the
// platform, for a caller that sends the built code itself. keep is called from the
// build's own goroutines, and the artifact's files are removed once it returns, so
// it reads what it needs before it does. One Capture runs at a time.
func Capture(keep SlotSink, build func() error) error {
	previous := slotSink
	slotSink = keep
	defer func() { slotSink = previous }()
	return build()
}

// sendSourceToOperator is the build paths' single exit, through the active sink.
// It takes the artifact it was already constructing. It used to take eleven
// consecutive parameters, nine of them strings, and the wrapper facts would have
// made thirteen — at which point transposing two arguments still compiles and
// quietly deploys a function under the wrong backend.
func sendSourceToOperator(a FuncArtifact) error {
	return slotSink(a)
}
