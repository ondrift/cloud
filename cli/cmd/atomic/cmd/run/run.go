// run.go — `drift atomic run <dir>`. Local development server with hot
// reload. Mirrors the deploy.go shape — six per-language paths
// (Go/Rust/Python/Node/Ruby/PHP) sharing one fsnotify-based file
// watcher + one debounce + one in-process subprocess supervisor.
//
// Per-language `generate*` methods on the `devRunner` struct write
// the wrapper into the user's source directory; per-language
// `buildAndRun*` methods (or the shared `runInterpreted`) start the
// subprocess. On every save (400ms-debounced), the runner kills the
// child, regenerates the wrapper, and rebuilds.
//
// As with deploy.go, a future refactor could split the per-language
// methods into one file per language for readability.
package atomic_cmd

import (
	"bufio"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	atomic_cmd "github.com/ondrift/cloud/cli/cmd/atomic/cmd/deploy"
	atomic_common "github.com/ondrift/cloud/cli/cmd/atomic/common"
	"github.com/ondrift/cloud/cli/cmd/atomic/localsql"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

// ==========================================================
// Embedded templates: Go server + Python/Node wrappers + SDKs
// ==========================================================

//go:embed default/server_post.txt
var defaultGolangServerPost string

//go:embed default/server_get.txt
var defaultGolangServerGet string

//go:embed default/wrapper_post_python.txt
var wrapperPostPython string

//go:embed default/wrapper_get_python.txt
var wrapperGetPython string

//go:embed default/wrapper_post_node.txt
var wrapperPostNode string

//go:embed default/wrapper_get_node.txt
var wrapperGetNode string

//go:embed default/wrapper_post_ruby.txt
var wrapperPostRuby string

//go:embed default/wrapper_get_ruby.txt
var wrapperGetRuby string

//go:embed default/wrapper_post_php.txt
var wrapperPostPHP string

//go:embed default/wrapper_get_php.txt
var wrapperGetPHP string

//go:embed default/wrapper_post_rust.txt
var wrapperPostRust string

//go:embed default/wrapper_get_rust.txt
var wrapperGetRust string

//go:embed default/cargo_template.toml
var cargoTemplate string

// ==========================================================
// Public command factory
// ==========================================================

// Run is `drift atomic run <folder>` — one declared function, served locally
// with hot reload.
//
// resolve is supplied by the caller that can read a Driftfile, for the same
// reason the deploy command takes one: this package sits below the manifest
// parser and must not import it back.
func Run(resolve func(dir string) ([]atomic_cmd.FunctionSpec, error)) *cobra.Command {
	var portOverride int
	var quiet bool
	var pick string
	var withSQL bool
	cmd := &cobra.Command{
		Use:   "run [function folder]",
		Short: "Run a declared function locally with hot reload",
		Long: "Serve one of the project's functions on localhost, rebuilding it whenever the " +
			"source changes.\n\nWhich function, and everything about it, comes from the " +
			"Driftfile. A folder declaring several needs --function to say which one to run. " +
			"Workers are not served here: they run on a slice, after `drift apply`.\n\n" +
			"With --sql the function gets the Driftfile's SQL databases as SQLite files on " +
			"this computer, filled from their schema, migrations and seed. They are new on each " +
			"run, keep their data while the command runs, and are removed when you stop it. " +
			"Login (Deed) still needs a slice.",
		Example: "  drift atomic run ./atomic\n  drift atomic run ./atomic --function post:users\n" +
			"  drift atomic run ./atomic --sql",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			srcDir := args[0]
			absSrc, err := filepath.Abs(srcDir)
			if err != nil {
				return fmt.Errorf("resolve path: %w", err)
			}

			specs, err := resolve(absSrc)
			if err != nil {
				return err
			}
			spec, err := selectFunction(functionsOnly(specs), pick, srcDir)
			if err != nil {
				return err
			}

			// A queue function has no URL on the slice — it is registered under
			// a method no request can match. Locally it is served as a POST so
			// there is something to push a message at by hand. The handler's own
			// signature is unchanged; only the wrapper boundary differs.
			method, name := spec.Wire()
			if spec.Trigger() == "queue" {
				method = "post"
			}

			callable, err := atomic_common.FindCallable(absSrc, spec.Handler)
			if err != nil {
				return err
			}
			language, sourceFile := atomic_common.BuildLanguage(callable.Language), callable.SourceFile

			port := portOverride
			if port == 0 {
				port = 3000
			}

			// The databases come first: a file that fails to apply stops the run
			// before anything is announced, installed or built.
			var database *localsql.Server
			var databaseDir string
			if withSQL {
				if databaseDir, err = os.MkdirTemp("", "drift_atomic_sql_*"); err != nil {
					return fmt.Errorf("create temp dir: %w", err)
				}
				defer os.RemoveAll(databaseDir)
				if database, err = startSQL(databaseDir, localsql.Declared()); err != nil {
					return err
				}
				defer database.Close()
				if !quiet {
					fmt.Printf("🗄️  SQL databases are in %s until you stop this command\n", databaseDir)
				}
			}

			if !quiet {
				fmt.Printf("▶️  Running %s function '%s /%s' on http://localhost:%d\n", language, strings.ToUpper(method), name, port)
			}

			// Create a persistent temp workspace for this run session
			workDir, err := os.MkdirTemp("", "drift_atomic_run_*")
			if err != nil {
				return fmt.Errorf("create temp dir: %w", err)
			}
			// Clean up on exit
			defer os.RemoveAll(workDir)

			// Initial sync & start
			runner := &devRunner{
				database:   database,
				srcDir:     absSrc,
				workDir:    workDir,
				method:     strings.ToLower(method),
				name:       name,
				handler:    spec.Handler,
				response:   spec.Response,
				port:       port,
				language:   language,
				sourceFile: sourceFile,
				procLock:   &sync.Mutex{},
			}

			if err := runner.syncWorkspace(); err != nil {
				return err
			}
			if err := runner.generateMain(); err != nil {
				return err
			}
			if err := runner.installDeps(); err != nil {
				log.Printf("dependency install warning: %v", err)
			}
			if err := runner.buildAndRun(); err != nil {
				log.Printf("initial build failed, staying in watch mode: %v", err)
			}

			// Ctrl+C ends the process without running the deferred cleanup, which
			// would leave the database files behind.
			if database != nil {
				stop := make(chan os.Signal, 1)
				signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
				go func() {
					<-stop
					runner.stopProcess()
					database.Close()
					_ = os.RemoveAll(databaseDir)
					_ = os.RemoveAll(workDir)
					os.Exit(0)
				}()
			}

			// Start watching for changes (recursive)
			return runner.watchAndReload()
		},
	}

	cmd.Flags().IntVar(&portOverride, "port", 0, "Bind to this port (default 3000)")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "Suppress the startup banner")
	cmd.Flags().StringVar(&pick, "function", "", "Which declared function to run, by name (e.g. post:users)")
	cmd.Flags().BoolVar(&withSQL, "sql", false, "Give the function the Driftfile's SQL databases, as SQLite files on this computer")

	return cmd
}

// startSQL serves the declared databases from dir.
func startSQL(dir string, databases []localsql.Database) (*localsql.Server, error) {
	if len(databases) == 0 {
		return nil, errors.New("--sql gives the function the Driftfile's SQL databases, and it declares none: " +
			"add an `sql` block to `backbone`")
	}
	return localsql.Start(dir, databases)
}

// functionsOnly drops the Workers from a folder's declarations. This command serves
// one function over HTTP; a Worker answers no request, and runs under `drift file
// run`, where the runner's supervisor starts it as a slice does.
func functionsOnly(specs []atomic_cmd.FunctionSpec) []atomic_cmd.FunctionSpec {
	out := make([]atomic_cmd.FunctionSpec, 0, len(specs))
	for _, s := range specs {
		if !s.IsWorker() {
			out = append(out, s)
		}
	}
	return out
}

// selectFunction picks the one function to serve. A folder declaring exactly
// one needs no flag; several need --function, and the error lists them rather
// than leaving the reader to open the Driftfile.
func selectFunction(specs []atomic_cmd.FunctionSpec, pick, dir string) (atomic_cmd.FunctionSpec, error) {
	if pick != "" {
		for _, s := range specs {
			if s.Name == pick {
				return s, nil
			}
		}
		return atomic_cmd.FunctionSpec{}, fmt.Errorf("no function called %q is declared in %s; declared there: %s",
			pick, dir, strings.Join(specNames(specs), ", "))
	}
	if len(specs) == 1 {
		return specs[0], nil
	}
	if len(specs) == 0 {
		return atomic_cmd.FunctionSpec{}, fmt.Errorf(
			"%s declares no functions, only workers; a worker answers no request, so it runs on a slice: `drift apply`", dir)
	}
	return atomic_cmd.FunctionSpec{}, fmt.Errorf(
		"%s declares %d functions and this serves one at a time; pick it with --function: %s",
		dir, len(specs), strings.Join(specNames(specs), ", "))
}

func specNames(specs []atomic_cmd.FunctionSpec) []string {
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	sort.Strings(names)
	return names
}

// ==========================================================
// devRunner orchestrates sync → generate → (install deps) → build → run → reload
// ==========================================================

type devRunner struct {
	srcDir     string
	workDir    string
	method     string // get/post/...
	name       string // route/resource name
	handler    string // the callable the Driftfile bound this function to
	response   string // the declared response format: "", "envelope", "json" or "raw"
	port       int
	language   string // "native", "python", "node", "ruby", "php", "rust"
	sourceFile string // filename with extension (e.g., "checkout.py")

	proc     *exec.Cmd
	procLock *sync.Mutex

	database *localsql.Server // nil without --sql
}

// ---------- generateMain ----------

func (r *devRunner) generateMain() error {
	switch r.language {
	case "python":
		return r.generatePython()
	case "node":
		return r.generateNode()
	case "ruby":
		return r.generateRuby()
	case "php":
		return r.generatePHP()
	case "rust":
		return r.generateRust()
	default:
		return r.generateGo()
	}
}

// installDeps installs the user's declared dependencies (the Drift SDK
// among them) for the interpreted languages into the run workspace, when
// a manifest is present. The CLI is SDK-agnostic — it installs whatever
// the manifest declares. Go and Rust resolve their deps in buildAndRun.
func (r *devRunner) installDeps() error {
	switch r.language {
	case "python":
		reqPath := filepath.Join(r.srcDir, "requirements.txt")
		if _, err := os.Stat(reqPath); err != nil {
			return nil
		}
		fmt.Println("📦 Installing Python dependencies...")
		return runCmd(r.workDir, "pip3", "install", "-t", filepath.Join(r.workDir, "vendor"), "-r", reqPath, "--quiet")

	case "node":
		pkgPath := filepath.Join(r.srcDir, "package.json")
		if _, err := os.Stat(pkgPath); err != nil {
			return nil
		}
		if data, err := os.ReadFile(pkgPath); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "package.json"), data, 0o644) // #nosec G306 -- build-time artefact
		}
		if lockData, err := os.ReadFile(filepath.Join(r.srcDir, "package-lock.json")); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "package-lock.json"), lockData, 0o644) // #nosec G306 -- build-time artefact
		}
		fmt.Println("📦 Installing Node dependencies...")
		return runCmd(r.workDir, "npm", "install", "--silent")

	case "ruby":
		gemfilePath := filepath.Join(r.srcDir, "Gemfile")
		if _, err := os.Stat(gemfilePath); err != nil {
			return nil
		}
		if data, err := os.ReadFile(gemfilePath); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "Gemfile"), data, 0o644) // #nosec G306 -- build-time artefact
		}
		if lockData, err := os.ReadFile(filepath.Join(r.srcDir, "Gemfile.lock")); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "Gemfile.lock"), lockData, 0o644) // #nosec G306 -- build-time artefact
		}
		rb, err := atomic_common.FindRuby()
		if err != nil {
			return err
		}
		fmt.Printf("📦 Installing Ruby dependencies (ruby %s)...\n", rb.Version)
		return runCmdEnv(r.workDir, []string{
			"PATH=" + rb.BinDir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"BUNDLE_PATH=vendor/bundle",
			"BUNDLE_WITHOUT=development:test",
		}, rb.Bundle, "install", "--standalone", "--quiet")

	case "php":
		composerPath := filepath.Join(r.srcDir, "composer.json")
		if _, err := os.Stat(composerPath); err != nil {
			return nil
		}
		if data, err := os.ReadFile(composerPath); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "composer.json"), data, 0o644) // #nosec G306 -- build-time artefact
		}
		if lockData, err := os.ReadFile(filepath.Join(r.srcDir, "composer.lock")); err == nil { // #nosec G304 -- controlled base dir
			_ = os.WriteFile(filepath.Join(r.workDir, "composer.lock"), lockData, 0o644) // #nosec G306 -- build-time artefact
		}
		fmt.Println("📦 Installing PHP dependencies...")
		return runCmd(r.workDir, "composer", "install", "--no-dev", "--quiet", "--no-interaction")

	default:
		return nil // Go and Rust deps handled in buildAndRun
	}
}

// ---------- buildAndRun ----------

func (r *devRunner) buildAndRun() error {
	switch r.language {
	case "python":
		return r.runInterpreted("python3", "app.py")
	case "node":
		return r.runInterpreted("node", "app.js")
	case "ruby":
		rb, err := atomic_common.FindRuby()
		if err != nil {
			return err
		}
		return r.runInterpreted(rb.Ruby, "app.rb")
	case "php":
		return r.runInterpreted("php", "app.php")
	case "rust":
		return r.buildAndRunRust()
	default:
		return r.buildAndRunGo()
	}
}

// processEnv is the environment every language's function process starts
// with: this one's, the project's .env, the port, and the Driftfile's declared
// queues for the SDK's in-process store to create before its first queue call.
// DRIFT_RESPONSE is the function's declared response format, for the local
// server to write replies in; it is set even when empty, so that nothing
// inherited stands in for the declaration. With --sql, DRIFT_SQL_URL tells the
// SDK where its SQL statements go; every other store stays in the process.
func (r *devRunner) processEnv() []string {
	envs, _ := readDotEnv(filepath.Join(r.srcDir, ".env"))
	runEnv := os.Environ()
	runEnv = append(runEnv, envs...)
	runEnv = append(runEnv, fmt.Sprintf("PORT=%d", r.port), "DRIFT_RESPONSE="+r.response)
	if q := atomic_cmd.DeclaredQueuesEnv(); q != "" {
		runEnv = append(runEnv, q)
	}
	if r.database != nil {
		runEnv = append(runEnv, "DRIFT_SQL_URL="+r.database.URL())
	}
	return runEnv
}

func (r *devRunner) runInterpreted(interpreter, entryPoint string) error {
	r.stopProcess()

	cmd := exec.Command(interpreter, entryPoint) // #nosec G204 — controlled interpreter + entry point
	cmd.Dir = r.workDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = r.processEnv()

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", interpreter, err)
	}

	r.procLock.Lock()
	r.proc = cmd
	r.procLock.Unlock()

	go func() {
		_ = cmd.Wait()
	}()

	fmt.Printf("✅ Server started (PID %d)\n", cmd.Process.Pid)
	return nil
}

// ---------- stop / sync / rebuild / watch ----------

func (r *devRunner) stopProcess() {
	r.procLock.Lock()
	defer r.procLock.Unlock()
	if r.proc != nil && r.proc.Process != nil {
		// Try graceful stop on POSIX
		if runtime.GOOS != "windows" {
			_ = r.proc.Process.Signal(os.Interrupt)
			done := make(chan struct{})
			go func() { _ = r.proc.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(800 * time.Millisecond):
				_ = r.proc.Process.Kill()
			}
		} else {
			_ = r.proc.Process.Kill()
		}
		r.proc = nil
	}
	// A transaction does not outlive the process that began it.
	if r.database != nil {
		r.database.RollbackAll()
	}
}

func (r *devRunner) syncWorkspace() error {
	// Copy entire srcDir → workDir, filtering out junk. Then we overwrite main/app later.
	filters := []string{`.git`, `.idea`, `.vscode`, `node_modules`, `vendor`, `app`, `bin`, `dist`}
	if err := copyDir(r.srcDir, r.workDir, filters); err != nil {
		return fmt.Errorf("sync workspace: %w", err)
	}
	return nil
}

func (r *devRunner) rebuild() error {
	// Re-sync to pick up any new files/deletions
	if err := r.syncWorkspace(); err != nil {
		return err
	}
	if err := r.generateMain(); err != nil {
		return err
	}
	if err := r.buildAndRun(); err != nil {
		log.Printf("build/run failed: %v", err)
		return err
	}
	return nil
}

func (r *devRunner) watchAndReload() error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()

	// Recursively watch the srcDir
	if err := addRecursive(watcher, r.srcDir); err != nil {
		return err
	}

	// Debounce changes to avoid burst rebuilds
	var (
		debounceMu sync.Mutex
		debounce   *time.Timer
		trigger    = func() {
			debounceMu.Lock()
			defer debounceMu.Unlock()
			if debounce != nil {
				debounce.Stop()
			}
			debounce = time.AfterFunc(400*time.Millisecond, func() {
				fmt.Println("\n🔄 Change detected — rebuilding…")
				if err := r.rebuild(); err != nil {
					// keep watching even if rebuild fails
				}
			})
		}
	)

	// Handle Ctrl+C to clean up
	go func() {
		sig := make(chan os.Signal, 1)
		// signal.Notify is platform-dependent; keep it simple
		// (caller process handles SIGINT; we just ensure child is stopped on exit)
		<-sig
		r.stopProcess()
		os.Exit(0)
	}()

	for {
		select {
		case ev, ok := <-watcher.Events:
			if !ok {
				return errors.New("watcher closed")
			}
			// Ignore temporary/editor files
			if isIgnorablePath(ev.Name) {
				continue
			}
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
				trigger()
				// If a new directory was created, start watching it
				if ev.Op&fsnotify.Create != 0 {
					if stat, err := os.Stat(ev.Name); err == nil && stat.IsDir() {
						_ = addRecursive(watcher, ev.Name)
					}
				}
			}
		case err := <-watcher.Errors:
			if err != nil {
				log.Printf("watcher error: %v", err)
			}
		}
	}
}

// ==========================================================
// Utilities
// ==========================================================

// #nosec G204 -- the slice's entire purpose is to spawn user-supplied subprocesses. Sandboxed via the FROM scratch image (no shell), read-only rootfs, all capabilities dropped, non-root uid 1000, RLIMIT_AS memory cap, semaphore-bounded concurrency, per-invocation tmpdir isolation. This is the platform's design, not a bug.
func runCmd(dir string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runCmdEnv is runCmd with extra environment variables appended to the
// inherited environment (later entries win on duplicate keys, so callers can
// override e.g. PATH). Used for toolchains that need a specific interpreter on
// PATH or config via env (e.g. host Ruby + BUNDLE_PATH).
func runCmdEnv(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...) // #nosec G204 -- name is a discovered toolchain binary, not user input
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func addRecursive(w *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if isFilteredDir(d.Name()) {
				return filepath.SkipDir
			}
			return w.Add(p)
		}
		return nil
	})
}

func isFilteredDir(name string) bool {
	switch name {
	case ".git", ".idea", ".vscode", "node_modules", "vendor", "bin", "dist":
		return true
	default:
		return false
	}
}

func isIgnorablePath(p string) bool {
	base := filepath.Base(p)
	// Common editor swap files and temp artifacts
	ignorable := []string{".DS_Store", "4913"}
	for _, s := range ignorable {
		if base == s {
			return true
		}
	}
	// Vim/Emacs/JetBrains temp files
	if strings.HasPrefix(base, ".#") || strings.HasSuffix(base, "~") || strings.HasSuffix(base, ".swp") {
		return true
	}
	return false
}

func copyDir(src, dst string, exclude []string) error {
	// Ensure dst exists
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}

	excluded := map[string]struct{}{}
	for _, e := range exclude {
		excluded[e] = struct{}{}
	}

	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if rel == "." {
			return nil
		}
		// Skip excluded directories anywhere in the path
		parts := strings.Split(rel, string(os.PathSeparator))
		for _, p := range parts {
			if _, ok := excluded[p]; ok {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		// Copy files
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 — CLI tool reads user's own project files by design
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}

	out, err := os.Create(dst) // #nosec G304 — CLI tool writes to user's own workspace by design
	if err != nil {
		return err
	}
	defer func() {
		_ = out.Close()
	}()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// Simple .env reader (no external deps). Lines like KEY=VALUE, ignoring comments and empty lines.
func readDotEnv(path string) ([]string, error) {
	f, err := os.Open(path) // #nosec G304 — CLI tool reads user's .env file by design
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var envs []string
	scanner := bufio.NewScanner(f)
	re := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)\s*$`)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := re.FindStringSubmatch(line)
		if len(m) == 3 {
			key := m[1]
			val := m[2]
			// strip optional surrounding quotes
			val = strings.Trim(val, "\"'")
			envs = append(envs, fmt.Sprintf("%s=%s", key, val))
		}
	}
	return envs, nil
}
