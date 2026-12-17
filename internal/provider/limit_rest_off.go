package provider

import (
	"strings"
	"testing"
)

// RelayPoolLocal allows loopback custom URLs (127.0.0.1 / localhost) to be
// treated as relay pools inside tests; in production builds it is always true.
var RelayPoolLocal bool

// TakesLimitRestOff says LimitRestOff can be set for p in its editor: a
// provider the user added, and a plugin's provider, a moved built-in's
// among them. A plugin in front of a vendor whose 429 isn't a real limit
// (SenseNova's, on X) is better asked again than rested. A preset
// vendor's and a signed-in subscription's limits are the vendor's own,
// and they keep resting for them.
func (p Provider) TakesLimitRestOff() bool {
	if p.IsPlugin() {
		return true
	}
	return p.Account == nil && p.Preset == "" && hasEndpoint(p) && !subscriptionID(p.ID)
}

// IsRelayPool reports whether p is a third-party relay / aggregator / pooled
// API gateway whose transient errors, 429s, or upstream-node balance/quota
// errors affect individual upstream nodes/models rather than the whole API key.
// Direct vendor APIs, OpenRouter, OpenCode, Cline, Kilo, Remote Magpie,
// plugins, and signed-in subscription accounts are excluded.
func (p Provider) IsRelayPool() bool {
	if p.ID == "" || p.Account != nil || p.IsPlugin() || p.IsRemoteMagpie() ||
		p.IsAzure() || p.IsBedrock() || p.IsVertex() || p.IsOpenCode() || p.PicksUpstream() ||
		p.IsCline() || p.IsKilo() ||
		p.Preset == "openrouter" || p.Preset == "opencode-zen" || p.Preset == "opencode-go" ||
		subscriptionID(p.ID) || !hasEndpoint(p) {
		return false
	}
	var hosts []string
	for _, raw := range []string{p.Chat, p.Responses, p.Anthropic} {
		h := strings.ToLower(hostnameOf(strings.TrimSpace(raw)))
		if h != "" {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		return false
	}
	vHosts := vendorPresetHosts()
	if p.Preset != "" {
		if relayPreset(p.Preset) {
			return true
		}
		if pr := Preset(p.Preset); pr != nil && pr.Kind == KindVendor {
			for _, h := range hosts {
				if !vHosts[h] && !isLoopback(h) {
					return true
				}
			}
			return false
		}
		return false
	}
	allowLoopback := !testing.Testing() || RelayPoolLocal
	for _, h := range hosts {
		if !vHosts[h] && (allowLoopback || !isLoopback(h)) {
			return true
		}
	}
	return false
}
