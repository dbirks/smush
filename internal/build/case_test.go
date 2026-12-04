package build

import (
	"regexp"
	"testing"
)

func TestNodeModulesInputCaseInsensitive(t *testing.T) {
	filter := regexp.MustCompile(policyFilter)
	for _, path := range []string{"node_modules/react/index.js", "Node_Modules/react/index.js", "node_modules/outer/NODE_MODULES/react/index.js"} {
		if !isNodeModulesInput(path) || packageOfInput(path) != "react" || !filter.MatchString(path) {
			t.Errorf("input %q: classified=%v package=%q policy=%v", path, isNodeModulesInput(path), packageOfInput(path), filter.MatchString(path))
		}
	}
	for _, path := range []string{"not_node_modules/react/index.js", "Node_ModulesExtra/react/index.js"} {
		if isNodeModulesInput(path) || packageOfInput(path) != "" || filter.MatchString(path) {
			t.Errorf("unexpected match: %q", path)
		}
	}
}

func TestMixedCaseNodeModulesInputsArePoliced(t *testing.T) {
	proj := t.TempDir()
	write(t, proj, "pnpm-lock.yaml", lockWith("leftpad-lite", "1.0.0"))
	for _, path := range []string{"node_modules/../evil.js", "Node_Modules/../evil.js", "node_modules/outer/NODE_MODULES/../evil.js"} {
		mf := &metafile{Inputs: map[string]metaInput{path: {Bytes: 1}}}
		if diags := lockedPackageCheck(proj, mf); len(diags) == 0 {
			t.Errorf("%s: expected a rejection", path)
		}
	}
}
