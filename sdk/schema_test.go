package sdk

import (
	"regexp"
	"strings"
	"testing"
)

func TestSchemaPatterns(t *testing.T) {
	inputs := []string{"", "aZ09_-", "ext.A.b", "ext..b", "ext.a.1", "ext.a.b.c", "ext.a.b\n", "é", "\xff"}
	for _, n := range []int{1, 43, 44, 63, 64, 65, 160, 161, 511, 512, 513} {
		s := strings.Repeat("A", n)
		inputs = append(inputs, s, "ext."+s+".op", "ext.Ns."+s, s+"\n", s+"é", s+"\xff")
	}
	for b := 0; b < 256; b++ {
		c := string([]byte{byte(b)})
		inputs = append(inputs, c, strings.Repeat("a", 43)+c, "ext."+c+".op", "ext.ns.op"+c)
	}
	check := func(pattern string, match func(string) bool) {
		t.Helper()
		re := regexp.MustCompile(pattern)
		for _, s := range inputs {
			if match(s) != re.MatchString(s) {
				t.Fatalf("matcher for %s differs on %q", pattern, s)
			}
		}
	}
	for _, p := range schemaPatterns {
		check(p.String(), p.MatchString)
	}
	check(`^[A-Za-z0-9_-]{44,512}$`, workspaceSkillToken.MatchString)
	other, err := schemaRegexp(`^[A-Za-z0-9_-]{1,161}$`)
	if err != nil || !other.MatchString(strings.Repeat("a", 161)) || other.MatchString(strings.Repeat("a", 162)) {
		t.Fatal("changed pattern did not use its own bounds")
	}
	if _, err := schemaRegexp("["); err == nil {
		t.Fatal("invalid pattern accepted")
	}
}

func TestHelloSchemaMatchesCore(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		valid       bool
	}{
		{"request", `{"type":"request","method":"hello","id":"a","params":{"versions":[1],"capabilities":{"myExt":[2,1]}}}`, true},
		{"request", `{"type":"request","method":"hello","id":"a","params":{"versions":[1,1]}}`, false},
		{"request", `{"type":"request","method":"hello","id":"a","params":{"versions":[1],"capabilities":{"1bad":[1]}}}`, false},
		{"request", `{"type":"request","method":"hello","id":"a","params":{"versions":[1]},"extra":true}`, false},
		{"success", `{"type":"response","method":"hello","ok":true,"id":"a","result":{"version":1,"epoch":"abc","capabilities":{"myExt":1}}}`, true},
		{"success", `{"type":"response","method":"hello","ok":true,"id":"a","result":{"version":1,"epoch":"a/b","capabilities":{}}}`, false},
		{"success", `{"type":"response","method":"hello","ok":true,"id":"a","result":{"version":1,"epoch":"abc"}}`, false},
	} {
		v, err := parseJSON([]byte(tc.frame))
		if err != nil {
			t.Fatal(err)
		}
		core := wireSchema()[tc.name].Validate(v)
		hello := helloWire()[tc.name].Validate(v)
		if (core == nil) != tc.valid || (hello == nil) != tc.valid {
			t.Errorf("%s: core=%v hello=%v", tc.frame, core, hello)
		}
	}
}
