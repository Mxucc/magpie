package gui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/agent"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/filememo"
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

// Saving providers-state.json on GET /api/providers writes to magpie's own
// cache folder and must not call filememo.Forget, which dropped every held
// catalog and woke every watcher on each Providers poll.
func TestProvidersPollKeepsFilememo(t *testing.T) {
	sandboxHome(t)
	forgetLastProviders()
	t.Cleanup(forgetLastProviders)
	if _, err := provider.Add(provider.Provider{
		ID:     "own",
		Name:   "Own",
		Chat:   "http://127.0.0.1:9/v1",
		Key:    "sk-own",
		Models: []string{"gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}
	srv := Handler(nil, nil)
	w := filememo.Written()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/providers", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/providers: %d %s", rec.Code, rec.Body)
	}
	select {
	case <-w:
		t.Fatal("GET /api/providers triggered filememo.Forget while caching providers-state.json")
	default:
	}
}

// Vendor quota reads and traffic counters wait on network sockets or read
// atomics rather than scanning session history, so they must not enter
// tightenGC (which narrows GOMAXPROCS and sets GOGC=10 process-wide).
func TestReadsUsageHistoryScope(t *testing.T) {
	for _, wantTrue := range []string{
		"/api/usage",
		"/api/usage/requests",
		"/api/usage/requests.csv",
		"/api/usage/requests/export",
		"/api/usage/requests/content",
		"/api/usage/mcp",
		"/api/usage/heatmap",
		"/api/usage/groups",
		"/api/sessions",
		"/api/sessions/123",
	} {
		if !readsUsageHistory(wantTrue) {
			t.Errorf("readsUsageHistory(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{
		"/api/usage/quotas",
		"/api/usage/quotas/refresh",
		"/api/usage/traffic",
		"/api/usage/checkins/off",
		"/api/groups",
		"/api/providers",
	} {
		if readsUsageHistory(wantFalse) {
			t.Errorf("readsUsageHistory(%q) = true, want false", wantFalse)
		}
	}
}

func BenchmarkAllPages411Providers2400Groups(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".config")
	b.Setenv("XDG_CONFIG_HOME", cfgDir)
	b.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	b.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	const nProviders = 411
	const nModels = 15
	const nGroups = 2400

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
		Groups:    make([]provider.Group, 0, nGroups),
	}
	for p := range nProviders {
		doc.Providers = append(doc.Providers, provider.Provider{
			ID:     fmt.Sprintf("prov-%03d", p),
			Name:   fmt.Sprintf("Provider %03d", p),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: models,
			Off:    p >= 282,
		})
	}
	for g := range nGroups {
		var members []string
		if g%5 == 0 {
			// Dead / unserved group with disabled provider only.
			members = append(members, fmt.Sprintf("prov-%03d/gpt-5-00", 282+(g%129)))
		} else {
			for k := range 6 {
				pid := (g*7 + k) % 282
				mid := (g + k) % nModels
				members = append(members, fmt.Sprintf("prov-%03d/gpt-5-%02d", pid, mid))
			}
		}
		doc.Groups = append(doc.Groups, provider.Group{
			ID:      fmt.Sprintf("tier-%04d", g),
			Name:    fmt.Sprintf("Tier %04d", g),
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
	now := time.Now()

	// Warm once so the 1-minute held catalog reflects steady-state navigation.
	_ = groupsState()

	b.Run("groupsStateWarm", func(b *testing.B) {
		for range b.N {
			st := groupsState()
			if len(st.Groups) < nGroups {
				b.Fatalf("groups=%d", len(st.Groups))
			}
		}
	})
	b.Run("providersStateWarm", func(b *testing.B) {
		for range b.N {
			u1, u2 := provider.Hold(), filememo.Hold()
			st := providersState()
			u2()
			u1()
			if len(st.Providers) != nProviders {
				b.Fatalf("providers=%d", len(st.Providers))
			}
		}
	})
	b.Run("dearMembersWarm", func(b *testing.B) {
		for range b.N {
			u := provider.Hold()
			_ = dearMembers(now)
			u()
		}
	})
	b.Run("groupModelsWarm", func(b *testing.B) {
		for range b.N {
			u := provider.Hold()
			m := groupModels()
			u()
			if len(m) == 0 {
				b.Fatal("empty groupModels")
			}
		}
	})
	b.Run("unservedGroupsWarm", func(b *testing.B) {
		for range b.N {
			u := provider.Hold()
			ug := provider.UnservedGroups("codex")
			u()
			if len(ug) < nGroups {
				b.Fatalf("unserved=%d", len(ug))
			}
		}
	})
}

func BenchmarkSave411Providers2400Groups(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".config")
	b.Setenv("XDG_CONFIG_HOME", cfgDir)
	b.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	b.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	prevChanged := catalog.Changed
	catalog.Changed = agent.SyncCatalogSoon
	b.Cleanup(func() {
		agent.SyncCatalogSettled()
		catalog.Changed = prevChanged
		forgetLastProviders()
	})

	const nProviders = 411
	const nModels = 15
	const nGroups = 2400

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
		Groups:    make([]provider.Group, 0, nGroups),
	}
	for p := range nProviders {
		doc.Providers = append(doc.Providers, provider.Provider{
			ID:     fmt.Sprintf("prov-%03d", p),
			Name:   fmt.Sprintf("Provider %03d", p),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: models,
			Off:    p >= 282,
		})
	}
	for g := range nGroups {
		var members []string
		if g%5 == 0 {
			members = append(members, fmt.Sprintf("prov-%03d/gpt-5-00", 282+(g%129)))
		} else {
			for k := range 6 {
				pid := (g*7 + k) % 282
				mid := (g + k) % nModels
				members = append(members, fmt.Sprintf("prov-%03d/gpt-5-%02d", pid, mid))
			}
		}
		doc.Groups = append(doc.Groups, provider.Group{
			ID:      fmt.Sprintf("tier-%04d", g),
			Name:    fmt.Sprintf("Tier %04d", g),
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
	srv := Handler(nil, nil)

	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		payload, err := json.Marshal(body)
		if err != nil {
			b.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}
	getOK := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}

	// Warm steady state before benchmarking saves.
	getOK("/api/state")
	getOK("/api/providers")
	getOK("/api/groups")
	agent.SyncCatalogSettled()

	b.Run("ProviderSavePOST", func(b *testing.B) {
		for i := range b.N {
			postJSON("/api/provider/save", map[string]any{
				"id":        "prov-007",
				"name":      fmt.Sprintf("Provider 007 (%d)", i),
				"chat":      "http://127.0.0.1:9/v1",
				"models":    models,
				"contexts":  map[string]int{},
				"outputs":   map[string]int{},
				"compacts":  map[string]int{},
				"priceRate": 1.0,
			})
		}
		agent.SyncCatalogSettled()
	})

	b.Run("ProviderSaveAndState", func(b *testing.B) {
		for i := range b.N {
			postJSON("/api/provider/save", map[string]any{
				"id":        "prov-007",
				"name":      fmt.Sprintf("Provider 007 (%d)", i),
				"chat":      "http://127.0.0.1:9/v1",
				"models":    models,
				"contexts":  map[string]int{},
				"outputs":   map[string]int{},
				"compacts":  map[string]int{},
				"priceRate": 1.0,
			})
			getOK("/api/state")
		}
		agent.SyncCatalogSettled()
	})

	b.Run("GroupSavePOST", func(b *testing.B) {
		for i := range b.N {
			postJSON("/api/groups/save", map[string]any{
				"id":      "tier-0042",
				"from":    "tier-0042",
				"name":    fmt.Sprintf("Tier 0042 (%d)", i),
				"note":    fmt.Sprintf("rev %d", i),
				"members": []string{"prov-001/gpt-5-01", "prov-002/gpt-5-02", "prov-003/gpt-5-03"},
				"placed":  []string{"prov-001/gpt-5-01", "prov-002/gpt-5-02", "prov-003/gpt-5-03"},
				"routing": provider.Ordered,
			})
		}
		agent.SyncCatalogSettled()
	})

	b.Run("GroupSaveAndFollowup", func(b *testing.B) {
		for i := range b.N {
			postJSON("/api/groups/save", map[string]any{
				"id":      "tier-0042",
				"from":    "tier-0042",
				"name":    fmt.Sprintf("Tier 0042 (%d)", i),
				"note":    fmt.Sprintf("rev %d", i),
				"members": []string{"prov-001/gpt-5-01", "prov-002/gpt-5-02", "prov-003/gpt-5-03"},
				"placed":  []string{"prov-001/gpt-5-01", "prov-002/gpt-5-02", "prov-003/gpt-5-03"},
				"routing": provider.Ordered,
			})
			getOK("/api/state")
			getOK("/api/providers")
			getOK("/api/groups")
		}
		agent.SyncCatalogSettled()
	})
}
