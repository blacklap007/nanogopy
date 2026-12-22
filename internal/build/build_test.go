package build

import "testing"

func TestParseTargets(t *testing.T) {
	all, err := ParseTargets("all")
	if err != nil || len(all) != len(Targets)-2 {
		t.Fatal(len(all), err)
	}
	two, err := ParseTargets("linux/amd64, windows/arm64,linux/amd64")
	if err != nil || len(two) != 2 {
		t.Fatal(two, err)
	}
	if _, err := ParseTargets("plan9/amd64"); err == nil {
		t.Error("unknown target accepted")
	}
	if err := CheckTargets(all); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"linux/amd64/musl", "linux/amd64,linux/arm64/musl"} {
		list, err := ParseTargets(name)
		if err != nil {
			t.Fatal(err)
		}
		if CheckTargets(list) == nil {
			t.Errorf("%s accepted without -experimental", name)
		}
	}
}

func TestMeta(t *testing.T) {
	for v, ok := range map[string]bool{"1.0": true, "1.2.3rc1": true, "2!1.0.post1.dev2+ab.1": true, "": false, "v1": false, "1.0-1": false, "1\n": false} {
		if err := (Meta{Name: "a-b", Version: v}).Check(); (err == nil) != ok {
			t.Errorf("version %q: %v", v, err)
		}
	}
	for n, ok := range map[string]bool{"a": true, "a.b_c-d": true, "-a": false, "a/b": false} {
		if err := (Meta{Name: n, Version: "1"}).Check(); (err == nil) != ok {
			t.Errorf("name %q: %v", n, err)
		}
	}
}
