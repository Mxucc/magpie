package gui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// groupsState holds the catalog on its own and finds each routing group's
// members at most once, even when groups nest in one another and callers
// reach groupsState outside api.go's middleware.
func TestGroupsStateBuildsOnceAndFindsNestedOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	for i := range 6 {
		p := provider.Provider{
			ID:     fmt.Sprintf("p%d", i),
			Name:   fmt.Sprintf("Provider %d", i),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: []string{"gpt-6.1-sol", "deepseek-v4"},
			Off:    i == 5,
		}
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []provider.Group{
		{ID: "tier-1", Name: "Tier 1", Members: []string{"p0/gpt-6.1-sol:high", "p1/deepseek-v4"}, Fast: []string{"p0/gpt-6.1-sol:high"}, Routing: provider.Ordered},
		{ID: "tier-2", Name: "Tier 2", Members: []string{"group/tier-1", "p2/deepseek-v4", "p5/deepseek-v4", "gone/deepseek-v4"}, Routing: provider.Ordered},
		{ID: "tier-3", Name: "Tier 3", Members: []string{"group/tier-2", "group/tier-1", "p3/gpt-6.1-sol"}, Routing: provider.Ordered},
	} {
		if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	provider.Changed()

	beforeAll := provider.AllBuilt.Load()
	beforeFound := provider.GroupsFound()
	st := groupsState()
	builtAll := provider.AllBuilt.Load() - beforeAll
	foundGroups := provider.GroupsFound() - beforeFound

	if builtAll > 2 {
		t.Fatalf("groupsState built providers %d times without outer Hold, want at most 2", builtAll)
	}
	// Each group in st.Groups is looked up at most once: tier-1 and tier-2
	// nested inside tier-2 and tier-3 are not resolved again per parent.
	if int(foundGroups) > len(st.Groups) {
		t.Fatalf("groupsState resolved group members %d times for %d groups, want at most once per group", foundGroups, len(st.Groups))
	}
}

func BenchmarkGroupsState300Providers(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".config")
	b.Setenv("XDG_CONFIG_HOME", cfgDir)
	b.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	b.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	const nProviders = 300
	const nModels = 35
	const nLadderGroups = 160

	models := make([]string, nModels)
	for m := range nModels {
		models[m] = fmt.Sprintf("gpt-5-%02d", m)
	}
	type rawFile struct {
		Providers []provider.Provider `json:"providers"`
		Groups    []provider.Group    `json:"groups"`
	}
	doc := rawFile{
		Providers: make([]provider.Provider, 0, nProviders),
		Groups:    make([]provider.Group, 0, nLadderGroups),
	}
	for p := range nProviders {
		doc.Providers = append(doc.Providers, provider.Provider{
			ID:     fmt.Sprintf("prov-%03d", p),
			Name:   fmt.Sprintf("Provider %03d", p),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: models,
			Off:    p >= 200,
		})
	}
	for g := range nLadderGroups {
		var members []string
		if g > 0 && g%4 != 0 {
			members = append(members, fmt.Sprintf("group/rung-%03d", g-1))
		}
		for k := range 8 {
			pid := (g*7 + k) % 200
			mid := (g + k) % nModels
			ref := fmt.Sprintf("prov-%03d/gpt-5-%02d", pid, mid)
			if k == 0 {
				ref += ":high"
			}
			members = append(members, ref)
		}
		members = append(members, fmt.Sprintf("prov-%03d/gpt-5-00", 200+(g%100)))
		members = append(members, "deleted-prov/gpt-5-00")
		doc.Groups = append(doc.Groups, provider.Group{
			ID:      fmt.Sprintf("rung-%03d", g),
			Name:    fmt.Sprintf("Rung %03d", g),
			Members: members,
			Routing: provider.Ordered,
		})
	}
	if err := os.MkdirAll(filepath.Dir(provider.Path()), 0o755); err != nil {
		b.Fatal(err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(provider.Path(), raw, 0o600); err != nil {
		b.Fatal(err)
	}
	provider.Changed()

	// Warm once so catalog cache files settle, then benchmark groupsState
	// under fresh Changed() (cold catalog + full /api/groups build).
	_ = groupsState()
	b.ResetTimer()
	for range b.N {
		provider.Changed()
		st := groupsState()
		if len(st.Groups) < nLadderGroups {
			b.Fatalf("got %d groups", len(st.Groups))
		}
	}
}

func BenchmarkGroupsState300ProvidersWarm(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".config")
	b.Setenv("XDG_CONFIG_HOME", cfgDir)
	b.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	b.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	const nProviders = 300
	const nModels = 35
	const nLadderGroups = 160

	models := make([]string, nModels)
	for m := range nModels {
		models[m] = fmt.Sprintf("gpt-5-%02d", m)
	}
	type rawFile struct {
		Providers []provider.Provider `json:"providers"`
		Groups    []provider.Group    `json:"groups"`
	}
	doc := rawFile{
		Providers: make([]provider.Provider, 0, nProviders),
		Groups:    make([]provider.Group, 0, nLadderGroups),
	}
	for p := range nProviders {
		doc.Providers = append(doc.Providers, provider.Provider{
			ID:     fmt.Sprintf("prov-%03d", p),
			Name:   fmt.Sprintf("Provider %03d", p),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: models,
			Off:    p >= 200,
		})
	}
	for g := range nLadderGroups {
		var members []string
		if g > 0 && g%4 != 0 {
			members = append(members, fmt.Sprintf("group/rung-%03d", g-1))
		}
		for k := range 8 {
			pid := (g*7 + k) % 200
			mid := (g + k) % nModels
			ref := fmt.Sprintf("prov-%03d/gpt-5-%02d", pid, mid)
			if k == 0 {
				ref += ":high"
			}
			members = append(members, ref)
		}
		members = append(members, fmt.Sprintf("prov-%03d/gpt-5-00", 200+(g%100)))
		members = append(members, "deleted-prov/gpt-5-00")
		doc.Groups = append(doc.Groups, provider.Group{
			ID:      fmt.Sprintf("rung-%03d", g),
			Name:    fmt.Sprintf("Rung %03d", g),
			Members: members,
			Routing: provider.Ordered,
		})
	}
	if err := os.MkdirAll(filepath.Dir(provider.Path()), 0o755); err != nil {
		b.Fatal(err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(provider.Path(), raw, 0o600); err != nil {
		b.Fatal(err)
	}
	provider.Changed()
	_ = groupsState()
	b.ResetTimer()
	for range b.N {
		st := groupsState()
		if len(st.Groups) < nLadderGroups {
			b.Fatalf("got %d groups", len(st.Groups))
		}
	}
}
