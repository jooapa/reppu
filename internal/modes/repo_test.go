package modes_test

import (
	"testing"

	"reppu/internal/modes/modestest"
)

// The extra modes kept outside Reppu load and keep their shape.
func TestRepoModesParse(t *testing.T) {
	set := modestest.Set(t)
	want := "vanilla,chat,code,larp,story"
	if got := set.Names(); joined(got) != want {
		t.Fatalf("names %v, want %s", got, want)
	}
	if !set.Get("chat").UsesMemory() {
		t.Fatal("memory flags")
	}
	if c, ok := set.Get("larp").Command("auto"); !ok || len(c.Options) != 3 || !c.More {
		t.Fatalf("larp auto %+v", c)
	}
	if c, ok := set.Get("larp").Command("show"); !ok || c.Count != 3 {
		t.Fatalf("larp show %+v", c)
	}
	if set.Get("code").Effort != "auto" {
		t.Fatal("code effort")
	}
	if !set.Get("code").Agent || set.Get("chat").Agent || set.FirstAgent().Name != "code" {
		t.Fatal("agent flags")
	}
	for _, n := range set.Names() {
		for _, c := range set.Get(n).Commands {
			if len(c.Steps) == 0 {
				t.Errorf("%s /%s has no steps", n, c.Name)
			}
		}
	}
}

func joined(s []string) string {
	out := ""
	for i, v := range s {
		if i > 0 {
			out += ","
		}
		out += v
	}
	return out
}
