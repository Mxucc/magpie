package provider

import "testing"

// The editor offers "Set it aside when out of quota or rate limited" to a
// provider the user added and to a plugin's provider (SenseNova's plugin,
// whose 429s pass in a moment: a user on X), a moved built-in's among
// them, which is a plugin's provider too; never to a preset vendor's or a
// signed-in subscription's.
func TestTakesLimitRestOff(t *testing.T) {
	moved := PluginForTest("cursor", "cursor")
	moved.Account.moved = true
	for _, c := range []struct {
		name string
		p    Provider
		want bool
	}{
		{"a relay of the user's", Provider{ID: "agg", Key: "k", Chat: "http://127.0.0.1:8317/v1"}, true},
		{"a plugin's", PluginAccountForTest("sensenova", "sensenova", "sensenova"), true},
		{"a moved built-in's", moved, true},
		{"a preset's", Provider{ID: "openai", Preset: "openai", Key: "k", Chat: "https://api.openai.com/v1"}, false},
		{"a signed-in subscription's", Provider{ID: "codex", Account: &Account{Agent: "codex", User: "me@example.com"}}, false},
	} {
		if got := c.p.TakesLimitRestOff(); got != c.want {
			t.Errorf("%s: takes it %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIsRelayPool(t *testing.T) {
	if got := (Provider{ID: "r2", Key: "k", Chat: "http://127.0.0.1:8317/v1"}).IsRelayPool(); got {
		t.Fatalf("custom localhost with RelayPoolLocal=false: IsRelayPool() = %v, want false", got)
	}
	RelayPoolLocal = true
	t.Cleanup(func() { RelayPoolLocal = false })
	for _, c := range []struct {
		name string
		p    Provider
		want bool
	}{
		{"custom external relay", Provider{ID: "r1", Key: "k", Chat: "https://relay.example.com/v1"}, true},
		{"custom localhost proxy", Provider{ID: "r2", Key: "k", Chat: "http://127.0.0.1:8317/v1"}, true},
		{"relay preset 302ai", Provider{ID: "302ai", Preset: "302ai", Key: "k", Chat: "https://api.302.ai/v1"}, true},
		{"relay preset siliconflow", Provider{ID: "sf", Preset: "siliconflow", Key: "k", Chat: "https://api.siliconflow.cn/v1"}, true},
		{"vendor preset on relay host", Provider{ID: "oai-relay", Preset: "openai", Key: "k", Chat: "https://my-relay.example.com/v1"}, true},
		{"vendor preset official host", Provider{ID: "openai", Preset: "openai", Key: "k", Chat: "https://api.openai.com/v1"}, false},
		{"custom ID at official openai host", Provider{ID: "my-oai", Key: "k", Chat: "https://api.openai.com/v1"}, false},
		{"vendor preset on loopback mock", Provider{ID: "openai", Preset: "openai", Key: "k", Chat: "http://127.0.0.1:9999/v1"}, false},
		{"local ollama preset", Provider{ID: "ollama", Preset: "ollama", Chat: "http://127.0.0.1:11434/v1"}, false},
		{"openrouter", Provider{ID: "openrouter", Preset: "openrouter", Key: "k", Chat: "https://openrouter.ai/api/v1"}, false},
		{"opencode-go", Provider{ID: "opencode-go", Preset: "opencode-go", Key: "k", Chat: "https://opencode.ai/zen/go/v1"}, false},
		{"clinepass", Provider{ID: "cline", Preset: "clinepass", Key: "clp_key", Chat: "https://api.cline.bot/api/v1"}, false},
		{"cline host without preset", Provider{ID: "cline-host", Key: "k", Chat: "https://api.cline.bot/api/v1"}, false},
		{"remote magpie", Provider{ID: "rem", Preset: RemoteMagpiePreset, Key: "k", Chat: "http://192.168.1.2:3425/v1"}, false},
		{"plugin", PluginAccountForTest("sensenova", "sensenova", "sensenova"), false},
		{"subscription account", Provider{ID: "codex", Account: &Account{Agent: "codex", User: "me@example.com"}}, false},
		{"no endpoint", Provider{ID: "bare", Key: "k"}, false},
	} {
		if got := c.p.IsRelayPool(); got != c.want {
			t.Errorf("%s: IsRelayPool() = %v, want %v", c.name, got, c.want)
		}
	}
}
