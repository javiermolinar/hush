package buildinfo

import "testing"

func TestParseAndCompareSemver(t *testing.T) {
	valid := []struct {
		in   string
		want Semver
	}{
		{"0.1.0", Semver{0, 1, 0}},
		{"v0.1.0", Semver{0, 1, 0}},
		{"v1.12.34", Semver{1, 12, 34}},
		{"0.0.0", Semver{0, 0, 0}},
	}
	for _, tc := range valid {
		got, ok := ParseSemver(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseSemver(%q) = (%+v, %v), want (%+v, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{"", "dev", "v0.1", "v0.1.0-rc.1", "v01.2.3", "v1.02.3", "v1.2.3+meta", "v1.2.a", "vv1.2.3"}
	for _, in := range invalid {
		if _, ok := ParseSemver(in); ok {
			t.Errorf("ParseSemver(%q) unexpectedly succeeded", in)
		}
	}

	if got := NormalizeVersion("0.2.3"); got != "v0.2.3" {
		t.Errorf("NormalizeVersion(0.2.3) = %q, want v0.2.3", got)
	}
	if got := NormalizeVersion(""); got != "dev" {
		t.Errorf("NormalizeVersion('') = %q, want dev", got)
	}

	cmp, ok := CompareSemver("v0.1.0", "v0.2.0")
	if !ok || cmp != -1 {
		t.Errorf("CompareSemver(v0.1.0, v0.2.0) = (%d, %v), want (-1, true)", cmp, ok)
	}
	cmp, ok = CompareSemver("v1.0.0", "1.0.0")
	if !ok || cmp != 0 {
		t.Errorf("CompareSemver(v1.0.0, 1.0.0) = (%d, %v), want (0, true)", cmp, ok)
	}
	cmp, ok = CompareSemver("v0.10.0", "v0.2.9")
	if !ok || cmp != 1 {
		t.Errorf("CompareSemver(v0.10.0, v0.2.9) = (%d, %v), want (1, true)", cmp, ok)
	}
	if _, ok := CompareSemver("dev", "v0.2.0"); ok {
		t.Errorf("CompareSemver(dev, v0.2.0) unexpectedly succeeded")
	}
}
