package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ondrift/cloud/cli/common"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// A person using Drift deals in slices, instances and the platform. What the
// platform runs on is not theirs to learn, so nothing the CLI says about itself
// may use the words of it.
//
// The words left off this list are ones Drift's users own: "node" (Node.js),
// "container" (the local Docker build, a cloud's blob container),
// "deployment" (Drift's own) and "manifest" (a dependency manifest).
var platformWords = regexp.MustCompile(`(?i)\b(` +
	`kubernetes|k8s|k3s|k3d|kubectl|kubelet|kube-[a-z]+|helm|clusters?|cluster-local|` +
	`pods?|namespaces?|side-?cars?|ingress|network ?polic(y|ies)|pvcs?|persistent ?volumes?|` +
	`stateful ?sets?|replica ?sets?|replicas?|roll-?outs?|containerd|kustomize|config ?maps?|` +
	`daemon ?sets?|taints?|readiness|liveness|cgroups?|control[- ]plane|operator` +
	`)\b`)

func TestNothingTheCLISaysNamesWhatThePlatformRunsOn(t *testing.T) {
	check := func(where, text string) {
		t.Helper()
		if found := platformWords.FindString(text); found != "" {
			t.Errorf("%s says %q:\n%s", where, found, strings.TrimSpace(text))
		}
	}

	walk(newRootCmd("test"), func(c *cobra.Command) {
		path := c.CommandPath()
		check(path+" Use", c.Use)
		check(path+" Short", c.Short)
		check(path+" Long", c.Long)
		check(path+" Example", c.Example)
		check(path+" Deprecated", c.Deprecated)
		flag := func(f *pflag.Flag) { check(path+" --"+f.Name, f.Usage) }
		c.Flags().VisitAll(flag)
		c.PersistentFlags().VisitAll(flag)
	})

	for _, c := range common.ErrorCodes() {
		check(c.Code+" meaning", c.Meaning)
		check(c.Code+" remedy", c.Remedy)
	}
}
