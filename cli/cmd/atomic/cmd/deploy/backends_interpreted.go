// backends_interpreted.go — multi-function backend deploys for the interpreted
// languages (Python/Node/Ruby/PHP). They all share one shape: stage the
// backend's source + install its declared dependencies ONCE, then for each
// declared function generate that language's wrapper (which imports the handler
// from its module) and tar the staged dir into one artifact per function.
//
// This mirrors DeployGoBackend (one dependency resolution per backend, one
// artifact per function); the per-function step here is cheap (write wrapper +
// tar, no compile), so it runs sequentially.
package atomic_cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ondrift/cloud/cli/common"
)

// interpretedLang carries the per-language bits the generic deployer needs.
// The import module is derived generically (file basename minus extension).
type interpretedLang struct {
	label   string                                                      // platform language label
	exts    map[string]bool                                             // source extensions
	install func(absFolder, stageDir string) error                      // copy manifest + install deps into stageDir
	wrapper func(stageDir, sourceModule, funcName, method string) error // write the per-function wrapper
}

var interpretedLangs = map[string]interpretedLang{
	"python": {label: "python", exts: map[string]bool{".py": true}, install: installPythonDeps, wrapper: generatePythonWrapper},
	"node":   {label: "node", exts: map[string]bool{".js": true, ".mjs": true, ".cjs": true}, install: installNodeDeps, wrapper: generateNodeWrapper},
	"ruby":   {label: "ruby", exts: map[string]bool{".rb": true}, install: installRubyDeps, wrapper: generateRubyWrapper},
	"php":    {label: "php", exts: map[string]bool{".php": true}, install: installPHPDeps, wrapper: generatePHPWrapper},
}

// DeployInterpretedBackend builds and deploys every function in a non-Go
// (interpreted) backend. Dependencies are installed once; each function then
// gets its own wrapper + archive.
//
// out receives one line per slot as it is shipped; nil writes nothing. See
// DeployGoBackend for why it is the caller's writer.
//
// It also returns the method-path of every function that deployed, and of
// every function this call never attempted because an earlier one in the same
// backend failed first: `drift apply` reports what landed and what did not
// when a run stops partway. Both are nil on success.
func DeployInterpretedBackend(el Backend, digest string, out io.Writer) ([]string, []string, error) {
	lg, ok := interpretedLangs[el.Lang]
	if !ok {
		return nil, nil, fmt.Errorf("multi-function %s backends aren't built yet (backend %q); "+
			"keep one function per folder for %s until it lands", el.Lang, el.Name, el.Lang)
	}

	stageDir, err := stageTempDir("drift-" + lg.label + "-backend-")
	if err != nil {
		return nil, nil, fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir) // #nosec G104

	// Stage the backend's source files (one language, flat).
	entries, err := os.ReadDir(el.Dir)
	if err != nil {
		return nil, nil, fmt.Errorf("read backend dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !lg.exts[filepath.Ext(e.Name())] {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(el.Dir, e.Name())) // #nosec G304
		if rerr != nil {
			return nil, nil, fmt.Errorf("read %s: %w", e.Name(), rerr)
		}
		if werr := os.WriteFile(filepath.Join(stageDir, e.Name()), data, 0o644); werr != nil { // #nosec G306
			return nil, nil, fmt.Errorf("write %s: %w", e.Name(), werr)
		}
	}

	// Install declared dependencies ONCE for the whole backend.
	if ierr := lg.install(el.Dir, stageDir); ierr != nil {
		return nil, nil, ierr
	}
	probe := interpretedSDKAnswersProbe(stageDir, el.Lang)

	// The developer's own folder is what is stored as the user-source: without
	// the tree an install left in it, because the stage above holds the one built
	// for the slice.
	userSrc, usErr := createUserSourceArchive(el.Dir, el.Name, el.Lang)
	if usErr == nil {
		defer os.Remove(userSrc) // #nosec G104
	} else {
		userSrc = ""
	}

	// Per function: write the wrapper bound to it, archive, and ship. Sequential
	// — the dependency install (the cost) is already done; tarring is cheap.
	// Stops at the first failure: a function after it was never attempted, and
	// the caller's summary says so.
	var firstErr error
	var succeeded []string
	stoppedAt := len(el.Funcs)
	for i, f := range el.Funcs {
		method, name := f.Spec.Wire()
		sourceModule := strings.TrimSuffix(f.SourceFile, filepath.Ext(f.SourceFile))
		if werr := lg.wrapper(stageDir, sourceModule, f.Spec.Handler, method); werr != nil {
			firstErr, stoppedAt = fmt.Errorf("%s: generate wrapper: %w", f.MethodPath(), werr), i
			break
		}
		archive, aerr := os.CreateTemp("", fmt.Sprintf("drift-%s-%s-*.tar.gz", lg.label, safeTmpName(name)))
		if aerr != nil {
			return succeeded, nil, fmt.Errorf("create archive temp: %w", aerr)
		}
		archivePath := archive.Name()
		archive.Close() // #nosec G104
		if terr := createTarGz(stageDir, archivePath); terr != nil {
			os.Remove(archivePath) // #nosec G104
			return succeeded, nil, fmt.Errorf("%s: archive: %w", f.MethodPath(), terr)
		}

		serr := sendToSink(FuncArtifact{
			Name: name, Method: method, Language: lg.label, Auth: f.Spec.Auth,
			Backend: el.Name, Stream: f.Spec.Stream, Response: f.Spec.Response,
			Secrets:  f.Spec.Secrets,
			Env:      f.Spec.Env,
			Probe:    probe,
			Triggers: triggersFor(f), Digest: DeployDigest(digest, f.Spec),
			SourcePath: archivePath, UserSourcePath: userSrc,
			// The same two facts the wrapper was just rendered from, so the slice
			// can render it itself on a restore.
			SourceModule: sourceModule, EntryFunc: f.Spec.Handler,
		})
		os.Remove(archivePath) // #nosec G104
		if serr != nil {
			firstErr, stoppedAt = fmt.Errorf("%s: %w", f.MethodPath(), serr), i
			if out != nil {
				fmt.Fprintf(out, "    %s %s\n", common.Cross(), f.MethodPath())
			}
			break
		}
		succeeded = append(succeeded, f.MethodPath())
		if out != nil {
			fmt.Fprintf(out, "    %s %s\n", common.Check(), f.MethodPath())
		}
	}
	var notAttempted []string
	if firstErr != nil {
		for _, f := range el.Funcs[stoppedAt+1:] {
			notAttempted = append(notAttempted, f.MethodPath())
		}
	}
	return succeeded, notAttempted, firstErr
}

// installPythonDeps installs the backend's requirements.txt (the Drift SDK
// among them) into stageDir/vendor — the wrapper prepends vendor/ to sys.path.
// A backend with no requirements.txt still gets the SDK vendored.
func installPythonDeps(absFolder, stageDir string) error {
	reqPath := filepath.Join(absFolder, "requirements.txt")
	// Stage requirements.txt next to the source (as node/php/ruby do their
	// manifests) so the install runs entirely within stageDir with relative
	// paths only — which keeps it bind-mountable when the build runs in a
	// container (absolute host paths in args wouldn't resolve at the /w mount).
	if data, rerr := os.ReadFile(reqPath); rerr == nil { // #nosec G304 -- controlled base dir
		if werr := os.WriteFile(filepath.Join(stageDir, "requirements.txt"), data, 0o644); werr != nil { // #nosec G306
			return fmt.Errorf("write staged requirements.txt: %w", werr)
		}
	}
	// Nothing but the SDK declared → copy it into vendor/ and skip the
	// container entirely (see sdkvendor.go). A MISSING manifest lands here too,
	// and must: the generated wrapper imports the SDK whether or not the
	// backend declared it, so returning early on absence ships a function that
	// deploys clean and fails at first invocation.
	if done, verr := tryVendorSDKOnly("python", absFolder, stageDir); verr != nil {
		return verr
	} else if done {
		return nil
	}
	// Mirror build_python.go: install the manifest verbatim into vendor/. No
	// --platform/--only-binary — a git-source dep (the SDK) isn't a prebuilt wheel.
	if out, err := runToolchain(toolchainCmd{lang: "python", dir: stageDir, name: "pip3", args: []string{"install", "-t", "vendor", "-r", "requirements.txt", "--quiet"}}); err != nil {
		return fmt.Errorf("pip install error: %w\n%s", err, string(out))
	}
	noteInstalledSDK("python", stageDir)
	return nil
}

// installNodeDeps mirrors build_node.go: copies package.json (+ lock) into the
// stage and runs npm with linux platform resolution. A backend with no
// package.json still gets the SDK vendored.
func installNodeDeps(absFolder, stageDir string) error {
	if data, rerr := os.ReadFile(filepath.Join(absFolder, "package.json")); rerr == nil { // #nosec G304
		if werr := os.WriteFile(filepath.Join(stageDir, "package.json"), data, 0o644); werr != nil { // #nosec G306
			return fmt.Errorf("write staged package.json: %w", werr)
		}
		if lockData, lerr := os.ReadFile(filepath.Join(absFolder, "package-lock.json")); lerr == nil { // #nosec G304
			_ = os.WriteFile(filepath.Join(stageDir, "package-lock.json"), lockData, 0o644) // #nosec G306
		}
	}
	// A missing package.json reaches here and must: app.js requires the SDK
	// whether or not the backend declared it.
	if done, verr := tryVendorSDKOnly("node", absFolder, stageDir); verr != nil {
		return verr
	} else if done {
		return nil
	}
	// --os/--cpu name the SLICE's platform, not this machine's, so npm resolves
	// the right optionalDependencies (sharp, argon2, …) for the runner.
	if out, err := runToolchain(toolchainCmd{lang: "node", dir: stageDir, name: "npm", args: []string{"install", "--production", "--silent", "--os=linux", "--cpu=" + npmCPU()}}); err != nil {
		return fmt.Errorf("npm install error: %w\n%s", err, string(out))
	}
	noteInstalledSDK("node", stageDir)
	return nil
}

// installRubyDeps mirrors build_ruby.go: copies the Gemfile (+ lock) and runs
// `bundle install --standalone` under a host Ruby >= 3.0. A backend with no
// Gemfile still gets the SDK vendored.
func installRubyDeps(absFolder, stageDir string) error {
	if data, rerr := os.ReadFile(filepath.Join(absFolder, "Gemfile")); rerr == nil { // #nosec G304
		if werr := os.WriteFile(filepath.Join(stageDir, "Gemfile"), data, 0o644); werr != nil { // #nosec G306
			return fmt.Errorf("write staged Gemfile: %w", werr)
		}
		if lockData, lerr := os.ReadFile(filepath.Join(absFolder, "Gemfile.lock")); lerr == nil { // #nosec G304
			_ = os.WriteFile(filepath.Join(stageDir, "Gemfile.lock"), lockData, 0o644) // #nosec G306
		}
	}
	// A missing Gemfile reaches here and must: the wrapper requires 'drift'
	// whether or not the backend declared it.
	if done, verr := tryVendorSDKOnly("ruby", absFolder, stageDir); verr != nil {
		return verr
	} else if done {
		return nil
	}
	// --standalone emits vendor/bundle/bundler/setup.rb which the wrapper loads
	// without requiring bundler at runtime. BUNDLE_PATH/WITHOUT go through env so
	// this works across bundler 2.x–4.x. The image owns the Ruby (no host Ruby to
	// discover) and runs under the slice's --platform, so a gem with a C extension
	// builds for the architecture the runner actually has.
	tc := toolchainCmd{
		lang: "ruby", dir: stageDir, name: "bundle",
		args: []string{"install", "--standalone", "--quiet"},
		env:  map[string]string{"BUNDLE_PATH": "vendor/bundle", "BUNDLE_WITHOUT": "development:test"},
	}
	if out, err := runToolchain(tc); err != nil {
		return fmt.Errorf("bundle install error (%s): %w\n%s", toolchainImage("ruby"), err, string(out))
	}
	noteInstalledSDK("ruby", stageDir)
	return nil
}

// installPHPDeps mirrors build_php.go: copies composer.json (+ lock) and runs
// `composer install --no-dev`. A backend with no composer.json still gets the
// SDK vendored.
func installPHPDeps(absFolder, stageDir string) error {
	if data, rerr := os.ReadFile(filepath.Join(absFolder, "composer.json")); rerr == nil { // #nosec G304
		if werr := os.WriteFile(filepath.Join(stageDir, "composer.json"), data, 0o644); werr != nil { // #nosec G306
			return fmt.Errorf("write staged composer.json: %w", werr)
		}
		if lockData, lerr := os.ReadFile(filepath.Join(absFolder, "composer.lock")); lerr == nil { // #nosec G304
			_ = os.WriteFile(filepath.Join(stageDir, "composer.lock"), lockData, 0o644) // #nosec G306
		}
	}
	// A missing composer.json reaches here and must: the wrapper require_once's
	// vendor/autoload.php whether or not the backend declared anything.
	if done, verr := tryVendorSDKOnly("php", absFolder, stageDir); verr != nil {
		return verr
	} else if done {
		return nil
	}
	if out, err := runToolchain(toolchainCmd{lang: "php", dir: stageDir, name: "composer", args: []string{"install", "--no-dev", "--ignore-platform-reqs", "--quiet", "--no-interaction"}}); err != nil {
		return fmt.Errorf("composer install error: %w\n%s", err, string(out))
	}
	noteInstalledSDK("php", stageDir)
	return nil
}
