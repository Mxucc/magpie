package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

func TestRelayPoolPerModelShortCooldownAndSiblingUnaffected(t *testing.T) {
	fresh(t)
	provider.RelayPoolLocal = true
	t.Cleanup(func() { provider.RelayPoolLocal = false })
	var mu sync.Mutex
	asked := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Model string `json:"model"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &q)
		mu.Lock()
		asked[q.Model]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch q.Model {
		case "gpt-5":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"rate limit reached; resets in 115h0m0s","type":"rate_limit_error"}}`)
		case "claude-sonnet-4-5":
			io.WriteString(w, chatOK)
		case "bad-bal":
			w.WriteHeader(http.StatusPaymentRequired)
			io.WriteString(w, `{"error":{"message":"Insufficient balance","type":"insufficient_balance"}}`)
		case "bad-quota":
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"insufficient_user_quota 额度已用完","type":"insufficient_quota"}}`)
		case "bad-503":
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"error":{"message":"upstream temporarily unavailable"}}`)
		}
	}))
	t.Cleanup(up.Close)

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, chatOK)
	}))
	t.Cleanup(backup.Close)

	if err := provider.Save(provider.Provider{
		ID:     "relaypool",
		Name:   "RelayPool",
		Key:    "sk-relay",
		Chat:   up.URL + "/v1",
		Models: []string{"gpt-5", "claude-sonnet-4-5", "bad-bal", "bad-quota", "bad-503"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(provider.Provider{
		ID:     "backup",
		Name:   "Backup",
		Key:    "sk-backup",
		Chat:   backup.URL + "/v1",
		Models: []string{"bad-503"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{
		ID:      "g503",
		Name:    "G503",
		Members: []string{"relaypool/bad-503", "backup/bad-503"},
		Routing: provider.Ordered,
	}); err != nil {
		t.Fatal(err)
	}

	s := New()
	for _, m := range []string{"gpt-5", "bad-bal", "bad-quota", "bad-503"} {
		target := "relaypool/" + m
		if m == "bad-503" {
			target = "group/g503"
		}
		code, body := postAs(t, s, "", `{"model":"`+target+`","messages":[{"role":"user","content":"hi"}]}`)
		if m == "bad-503" {
			if code != http.StatusOK {
				t.Fatalf("bad-503 failover failed: %d %s", code, body)
			}
		} else if code < 400 {
			t.Fatalf("%s unexpectedly succeeded: %d %s", m, code, body)
		}
		if _, whole := restOf("relaypool"); whole {
			t.Fatalf("%s rested whole relay provider instead of per-model", m)
		}
		r, ok := restOf("relaypool/" + m)
		if !ok {
			t.Fatalf("%s did not record per-model rest", m)
		}
		if d := time.Until(r.Until); d <= 0 || d > relayMaxRest+2*time.Second {
			t.Fatalf("%s rest %v exceeds relayMaxRest (%v)", m, d, relayMaxRest)
		}
		if keptRest(r) {
			t.Fatalf("%s rest marked keptRest=true (%+v); relay rests must not persist to rests.json", m, r)
		}
		sunk.Lock()
		_, wholeSunk := sunk.m["relaypool"]
		sunk.Unlock()
		if wholeSunk {
			t.Fatalf("%s sunk whole relay provider", m)
		}
	}

	// Sibling model on the exact same relay key stays completely unaffected and ready.
	code, body := postAs(t, s, "", `{"model":"relaypool/claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusOK {
		t.Fatalf("sibling model failed: %d %s", code, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked["claude-sonnet-4-5"] != 1 {
		t.Fatalf("sibling calls = %d, want 1", asked["claude-sonnet-4-5"])
	}
}

func TestRelayPoolAllRestingNeverSynthesizes429AndRecoversUpstream(t *testing.T) {
	fresh(t)
	provider.RelayPoolLocal = true
	t.Cleanup(func() { provider.RelayPoolLocal = false })
	oldPause := retryPause
	retryPause = time.Millisecond
	t.Cleanup(func() { retryPause = oldPause })

	var r1Calls, r2Calls atomic.Int32
	var r2Recover atomic.Bool

	r1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r1Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"insufficient_user_quota 当前分组负载已达上限","type":"insufficient_quota"}}`)
	}))
	t.Cleanup(r1.Close)

	r2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r2Calls.Add(1) == 1 || !r2Recover.Load() {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"当前并发数超限，请稍后重试","type":"rate_limit_error"}}`)
			return
		}
		io.WriteString(w, chatOK)
	}))
	t.Cleanup(r2.Close)

	if err := provider.Save(provider.Provider{ID: "r1", Name: "R1", Key: "k1", Chat: r1.URL + "/v1", Models: []string{"gpt-5"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(provider.Provider{ID: "r2", Name: "R2", Key: "k2", Chat: r2.URL + "/v1", Models: []string{"gpt-5"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "g", Name: "G", Members: []string{"r1/gpt-5", "r2/gpt-5"}, Routing: provider.Ordered, Patience: provider.PatienceOff}); err != nil {
		t.Fatal(err)
	}

	s := New()
	// First call puts both r1/gpt-5 and r2/gpt-5 into short cooldown (15s-60s).
	code, body := postAs(t, s, "", `{"model":"group/g","messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusTooManyRequests {
		t.Fatalf("first call status = %d %s, want 429", code, body)
	}
	if r1Calls.Load() != 1 || r2Calls.Load() != 1 {
		t.Fatalf("first call hits r1=%d r2=%d, want 1,1", r1Calls.Load(), r2Calls.Load())
	}

	// Both members are now resting! Next request must STILL hit upstream (never synthetic quotaHeld/timedHeld 429)
	// and fail over from still-failing r1 to recovered r2!
	r2Recover.Store(true)
	restingUntil.Lock()
	restingUntil.askedResting = nil
	restingUntil.Unlock()

	code, body = postAs(t, s, "", `{"model":"group/g","messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusOK || !strings.Contains(body, `"id"`) {
		t.Fatalf("recovery request while all resting failed: %d %s (r1=%d, r2=%d)", code, body, r1Calls.Load(), r2Calls.Load())
	}
	if r1Calls.Load() < 2 || r2Calls.Load() < 2 {
		t.Fatalf("expected real upstream fallback across both resting members, got r1=%d r2=%d", r1Calls.Load(), r2Calls.Load())
	}
	if _, still := restOf("r2/gpt-5"); still {
		t.Fatal("r2/gpt-5 rest should be cleared after answering")
	}
}

func TestRelayPoolStartupPurgesLegacyWholeKeyRestsAndNotices(t *testing.T) {
	fresh(t)
	if err := provider.Save(provider.Provider{
		ID:     "legacyrelay",
		Name:   "LegacyRelay",
		Key:    "k1",
		Chat:   "https://relay.example.com/v1",
		Models: []string{"gpt-5"},
	}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(7 * 24 * time.Hour)
	restsJSON, _ := json.Marshal(map[string]savedRest{
		"legacyrelay": {
			Rest: Rest{Why: failCredit, Status: 402, By: "credit", Failures: 4, Until: future, Key: "legacyrelay"},
		},
	})
	if err := os.WriteFile(restsPath(), restsJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	noticesJSON, _ := json.Marshal(map[string]LimitNotice{
		"legacyrelay": {
			Key: "legacyrelay", Why: failQuota, Status: 429, Error: "legacy quota", At: time.Now().Add(-time.Minute), Until: future,
		},
	})
	if err := os.WriteFile(filepath.Dir(restsPath())+"/limit-notices.json", noticesJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	restsLoaded.Lock()
	restsLoaded.from = map[string]bool{}
	restsLoaded.Unlock()
	noticesSaving.Lock()
	noticesSaving.loaded = nil
	noticesSaving.Unlock()

	loadRests()
	if r, ok := restOf("legacyrelay"); ok {
		t.Fatalf("legacy whole-key relay rest survived startup: %+v", r)
	}
	if n, ok := LimitNoticeOf("legacyrelay"); ok {
		t.Fatalf("legacy whole-key relay notice survived startup: %+v", n)
	}
}

func TestFirstPartyVendorKeepsStandardRestBehavior(t *testing.T) {
	fresh(t)
	s := New()
	vendor := candidate{
		p: provider.Provider{
			ID:     "openai",
			Preset: "openai",
			Key:    "sk-v",
			Chat:   "https://api.openai.com/v1",
			Models: []string{"gpt-5"},
		},
		model: "gpt-5",
		rest:  "openai",
	}
	r := s.restAfter(vendor, http.StatusPaymentRequired, http.Header{}, []byte(`{"error":{"message":"Insufficient balance"}}`))
	if r.Key != "openai" || r.By != "credit" || time.Until(r.Until) < 25*time.Minute {
		t.Fatalf("first-party vendor rest altered: %+v (until %v)", r, time.Until(r.Until))
	}
}
