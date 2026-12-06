package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Concurrent requests that miss keptFit together after a write share one
// build rather than each building the groups and their entries on its own:
// with hundreds of providers and groups, twenty requests building at once
// starved the CPU past the gateway's 30s unrouted guard.
func TestKeptFitConcurrentMissesShareOneBuild(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	defer func(h, k time.Duration) { heldFor, keptFor = h, k }(heldFor, keptFor)
	heldFor = 0
	keptFor = time.Minute

	const callers = 16
	var builds atomic.Int64
	start := make(chan struct{})
	firstIn := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	got := make([]int, callers)

	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release := Hold()
			defer release()
			<-start
			got[i] = keptOf("t-concurrent-kept", func() int {
				builds.Add(1)
				once.Do(func() { close(firstIn) })
				time.Sleep(40 * time.Millisecond)
				return 42
			})
		}(i)
	}
	close(start)
	<-firstIn
	wg.Wait()

	for i, v := range got {
		if v != 42 {
			t.Fatalf("caller %d got %d, want 42", i, v)
		}
	}
	if n := builds.Load(); n != 1 {
		t.Fatalf("concurrent misses built %d times, want 1 shared build", n)
	}
}

// AutoGroupsOn, AutoGroupsOfOneOn and AutoGroupSkip read providers.json
// through storedFile's memo rather than parsing the whole file from disk on
// every call.
func TestGroupFlagsReadProvidersThroughMemo(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	if err := Save(Provider{ID: "p0", Name: "P0", Key: "k", Chat: "http://127.0.0.1:9/v1", Models: []string{"m0"}}); err != nil {
		t.Fatal(err)
	}
	if err := SetAutoGroupSkip([]string{"p0"}); err != nil {
		t.Fatal(err)
	}
	// Let the file's mtime settle past filememo's 2s window, or hold filememo,
	// and check that repeated flag reads don't call read() anew.
	_ = AutoGroupsOn()
	before := fileReads.Load()
	for range 20 {
		if !AutoGroupsOn() || AutoGroupsOfOneOn() {
			t.Fatal("unexpected auto group flags")
		}
		if skip := AutoGroupSkip(); len(skip) != 1 || skip[0] != "p0" {
			t.Fatalf("skip: %v", skip)
		}
	}
	if n := fileReads.Load() - before; n != 0 {
		t.Fatalf("AutoGroups flag reads parsed providers.json from disk %d times, want 0", n)
	}
}

func writeLargeCatalogFixture(tb testing.TB, nProviders, nModels, nLadderGroups int) {
	tb.Helper()
	home := tb.TempDir()
	tb.Setenv("HOME", home)
	tb.Setenv("USERPROFILE", home)
	cfgDir := filepath.Join(home, ".config")
	tb.Setenv("XDG_CONFIG_HOME", cfgDir)
	tb.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	tb.Setenv("MAGPIE_NO_ACCOUNTS", "1")

	models := make([]string, nModels)
	for m := range nModels {
		models[m] = fmt.Sprintf("model-%02d", m)
	}
	f := file{
		Providers: make([]Provider, 0, nProviders),
		Groups:    make([]Group, 0, nLadderGroups),
	}
	for p := range nProviders {
		f.Providers = append(f.Providers, Provider{
			ID:     fmt.Sprintf("prov-%03d", p),
			Name:   fmt.Sprintf("Provider %03d", p),
			Key:    "sk-test",
			Chat:   "http://127.0.0.1:9/v1",
			Models: models,
			Off:    p >= (nProviders*2)/3,
		})
	}
	for g := range nLadderGroups {
		var members []string
		if g > 0 && g%4 != 0 {
			members = append(members, fmt.Sprintf("group/rung-%03d", g-1))
		}
		for k := range 8 {
			pid := (g*7 + k) % ((nProviders * 2) / 3)
			mid := (g + k) % nModels
			ref := fmt.Sprintf("prov-%03d/model-%02d", pid, mid)
			if k == 0 {
				ref += ":high"
			}
			members = append(members, ref)
		}
		var match []string
		if g%10 == 0 {
			match = []string{fmt.Sprintf("prov-*/model-%02d", g%nModels)}
		}
		f.Groups = append(f.Groups, Group{
			ID:      fmt.Sprintf("rung-%03d", g),
			Name:    fmt.Sprintf("Rung %03d", g),
			Members: members,
			Match:   match,
			Routing: Ordered,
		})
	}
	if err := os.MkdirAll(filepath.Dir(Path()), 0o755); err != nil {
		tb.Fatal(err)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(Path(), raw, 0o600); err != nil {
		tb.Fatal(err)
	}
	Changed()
}

func BenchmarkLargeCatalogGroups(b *testing.B) {
	writeLargeCatalogFixture(b, 300, 35, 160)
	b.ResetTimer()
	for range b.N {
		Changed()
		func() {
			defer Hold()()
			s := Served()
			if len(s) == 0 {
				b.Fatal("empty served")
			}
			if _, ms, ok := FindGroup("group/rung-159"); !ok || len(ms) == 0 {
				b.Fatal("rung-159 missing")
			}
		}()
	}
}
