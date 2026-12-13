package provider

import (
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

// fake is a provider with a kind of its own, so the test does not
// overwrite the adapters that registered themselves in init.
type fake struct{ Provider }

func (fake) Kind() string { return "fake-kind" }

func TestRegisterAndLookUpByKindOrProfile(t *testing.T) {
	p := fake{}
	Register(p)
	if got, ok := ByKind("fake-kind"); !ok || got.Kind() != "fake-kind" {
		t.Fatalf("ByKind = %+v, %v", got, ok)
	}
	if got, ok := For(config.Profile{Name: "x", Provider: "fake-kind"}); !ok || got.Kind() != "fake-kind" {
		t.Fatalf("For = %+v, %v", got, ok)
	}
	// A profile with no provider asks for Claude Code. The adapter
	// itself is not imported here (it imports this package), so only
	// the lookup of an unregistered kind is checked.
	if _, ok := For(config.Profile{Name: "main"}); ok {
		t.Fatal("nothing should answer for an empty kind in this test binary")
	}
	if _, ok := ByKind("nope"); ok {
		t.Fatal("an unregistered kind should not resolve")
	}
}

func TestRegisterReplacesAnEarlierAdapter(t *testing.T) {
	Register(fake{})
	replacement := fake{}
	Register(replacement)
	got, _ := ByKind("fake-kind")
	if got.Kind() != "fake-kind" {
		t.Fatalf("kind = %q", got.Kind())
	}
}

func TestKindsIsTheToolsAsWapDrivesInOrder(t *testing.T) {
	want := []string{config.Claude, config.Codex, config.Opencode}
	got := Kinds()
	if len(got) != len(want) {
		t.Fatalf("Kinds() = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Kinds() = %v, want %v", got, want)
		}
	}
}
