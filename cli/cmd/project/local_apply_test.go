package project

// The deploy pipeline in this package (deploy.go and what it calls), driven from
// this machine against a stub: the slice is created or resized, the manifest
// deployed, the keys and the alerts set. `drift apply` does not use it, the
// platform applies; these tests hold what the pipeline itself does.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ondrift/cloud/cli/cmd/slice"
	"github.com/ondrift/cloud/cli/common"
)

func runLocalApply(o applyOptions) error {
	if o.in == nil {
		o.in = os.Stdin
	}
	path, err := requireDriftfile()
	if err != nil {
		return err
	}
	if _, err := applyVariableSources(filepath.Dir(path), o.overrides, !o.noEnvFile, o.env); err != nil {
		return err
	}
	pre, post, err := ParseHooks(path)
	if err != nil {
		return err
	}
	if err := runHooks("pre_deploy", pre, filepath.Dir(path)); err != nil {
		return err
	}
	common.RefreshDriftfileSchema()
	c, err := CompileDriftfileEnv(path, o.env)
	if err != nil {
		return err
	}
	name := c.Manifest.Name()
	if _, _, err := preflightManifest(c.Manifest); err != nil {
		return err
	}
	if err := os.Setenv(common.SliceEnv, name); err != nil {
		return err
	}

	p, err := gatherPlan(c, o.answers.price >= 0 && !o.answers.useFree)
	if err != nil {
		return err
	}
	d := p.diff()
	printPlan(o.out, &planInputs{c: c, buildErr: p.buildErr}, answerOf(p, d, platformRequest{}))
	if p.buildErr != nil {
		return fmt.Errorf("the build cannot read this project, so nothing was applied: %w", p.buildErr)
	}
	if err := p.flowRefusal(); err != nil {
		return err
	}
	if p.priceAsked() && p.priceNewErr != nil {
		return fmt.Errorf("the platform could not quote the new shape, so its price cannot be agreed to: %w", p.priceNewErr)
	}
	if err := writeOnlyValuesSet(c); err != nil {
		return err
	}
	if err := o.settle(answerOf(p, d, platformRequest{})); err != nil {
		return err
	}

	switch {
	case p.live == nil:
		if err := slice.CreateWithShape(name, c.Shape, c.Free); err != nil {
			return err
		}
		if c.Free {
			if err := resizeToFile(name, c, -1, name); err != nil {
				return err
			}
		}
	case d.shapeChanged:
		ack := -1
		if p.priceAsked() {
			ack = p.priceNew
		}
		confirm := ""
		if len(d.removes) > 0 {
			confirm = name
		}
		if err := resizeToFile(name, c, ack, confirm); err != nil {
			return err
		}
	}

	if err := resolveSecretEnvRefs(c.Manifest); err != nil {
		return err
	}
	forceRedeploy = o.redeploy
	if err := deployManifest(c.Manifest, o.out); err != nil {
		return err
	}
	if err := applyAPIKeys(c, p, o.out); err != nil {
		return err
	}
	if err := applyAlerts(c, p, o.out); err != nil {
		return err
	}
	reportUnnamedResources(d.unnamed, o.out)
	return runHooks("post_deploy", post, filepath.Dir(path))
}

func resizeToFile(name string, c *Compiled, ack int, confirm string) error {
	err := slice.ResizeTo(name, c.Shape, ack, confirm)
	var refused *slice.ResizeRefused
	if errors.As(err, &refused) {
		return fmt.Errorf("%w.\n  Nothing was resized; run `drift plan` again", refused)
	}
	return err
}

func writeOnlyValuesSet(c *Compiled) error {
	var missing []string
	for _, w := range c.WriteOnly {
		switch {
		case !envSet(w.Env):
			missing = append(missing, fmt.Sprintf("%s reads $%s, which is not set", w.Address, w.Env))
		case w.Kind == "alert_webhook" && !webhookIsURL(os.Getenv(w.Env)):
			missing = append(missing, fmt.Sprintf("%s reads $%s, which is not an http(s) URL", w.Address, w.Env))
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("nothing was applied: %s", strings.Join(missing, "; "))
	}
	return nil
}

func applyAPIKeys(c *Compiled, p *planState, out io.Writer) error {
	wrote := false
	for _, w := range c.WriteOnly {
		if w.Kind != "api_key" {
			continue
		}
		key := bookingKeyOf(c, w.Address)
		method, route, _ := strings.Cut(key, ":")
		value := os.Getenv(w.Env)
		current := false
		for _, k := range p.keys[key] {
			if strings.EqualFold(k.Method, method) && k.Fingerprint == keyFingerprint(value) {
				current = true
			}
		}
		if current && p.keysErr == nil {
			continue
		}
		body, err := json.Marshal(map[string]string{"function": route, "method": strings.ToUpper(method), "key": value})
		if err != nil {
			return err
		}
		resp, err := common.DoJSONRequest(http.MethodPost, common.APIBaseURL+"/ops/atomic/auth", strings.NewReader(string(body)))
		if err != nil {
			return common.TransportError("set the API key of "+w.Address, err)
		}
		_, cerr := common.CheckResponse(resp, "set the API key of "+w.Address)
		_ = resp.Body.Close()
		if cerr != nil {
			return cerr
		}
		if !wrote {
			fmt.Fprintf(out, "  %s\n", common.AtomicHeader())
			wrote = true
		}
		fmt.Fprintf(out, "    %s %s key set from $%s\n", common.Check(), w.Address, w.Env)
	}
	return nil
}
