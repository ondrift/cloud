package project

import (
	"os"
	"strings"
	"testing"
)

func runApplyTest(t *testing.T, a applyAnswers, planFile string) (string, error) {
	t.Helper()
	if a.removes == nil {
		a.removes = map[string]bool{}
	}
	if a.dataLoss == nil {
		a.dataLoss = map[string]bool{}
	}
	var err error
	out := captureStdout(t, func() {
		err = runApply(applyOptions{noEnvFile: true, answers: a, planFile: planFile, out: os.Stdout, in: strings.NewReader("")})
	})
	return out, err
}

func noAnswers() applyAnswers {
	return applyAnswers{price: -1, removes: map[string]bool{}, dataLoss: map[string]bool{}}
}
