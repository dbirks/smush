package build

import "testing"

// A pnpm install keeps transitive packages under node_modules/.pnpm with no
// top-level link, so the package directory must keep its full prefix.
func TestPackageDirOfKeepsPnpmPrefix(t *testing.T) {
	cases := map[string]string{
		"node_modules/@smush/ui/dist/index.js": "node_modules/@smush/ui",
		"node_modules/react/index.js":          "node_modules/react",
		"node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/a.js": "node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol",
		"node_modules/a/node_modules/b/lib/x.js": "node_modules/a/node_modules/b",
	}
	for in, want := range cases {
		got, ok := packageDirOf(in)
		if !ok || got != want {
			t.Errorf("packageDirOf(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if _, ok := packageDirOf("node_modules/../x/y.js"); ok {
		t.Error("dot-dot component accepted")
	}
}
