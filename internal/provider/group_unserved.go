package provider

import (
	"cmp"
	"slices"
	"strings"
	"sync"
)

// Why a routing group of the user's is not offered to an agent
// (UnservedGroup.Why). The GUI says each in the page's language.
const (
	WhyGroupOff       = "switched off on the Routing page"
	WhyGroupUnticked  = "its models are unticked in their providers' model lists"
	WhyGroupTurnedOff = "its models are turned off for every request"
	WhyGroupNoServer  = "no provider serves its models now"
	WhyGroupAgentCant = "this agent can't use its models"
	// the three below the gateway serves: only the agent's lists leave
	// it out, and picking it puts it back in them (ShowFor)
	WhyGroupNarrowed  = "this agent is shown other providers and groups only"
	WhyGroupNotPicked = "not picked for this agent, which is shown only the models picked for it"
	WhyGroupTakenOut  = "taken out of this agent's model list"
)

// UnservedGroup is a routing group of the user's that an agent's lists
// may not offer, and why: its picker shows one it lacks all the same, so
// that a group is never gone from it without a word (@CHENGJIAHEGOXIS on
// X: DeepSeek-API-Agents, on on the Routing page, was in no section of
// Codex's picker).
type UnservedGroup struct {
	Ref   string   // group/<id>, as agents are given it
	Name  string   // as the user named it
	Icons []string // its members' providers' icons, each once
	// Why is one of the Why… words, "" for a group the agent's lists
	// offer
	Why string
}

// Pickable reports whether the gateway serves the group, which only the
// agent's own lists leave out: picked, it is put back in them (ShowFor).
func (u UnservedGroup) Pickable() bool {
	return u.Why == WhyGroupNarrowed || u.Why == WhyGroupNotPicked || u.Why == WhyGroupTakenOut
}

// UnservedGroups are the user's own routing groups, in the Routing page's
// order, each with why agent's lists (CatalogFor) leave it out, "" for
// one they offer. A group magpie found is left out of these, as is one
// the user removed, one that answers System One alone (DecisionGroup),
// and every group while the user's groups aren't served (Groups has none
// then).
func UnservedGroups(agent string) []UnservedGroup {
	key := strings.ToLower(strings.TrimSpace(agent))
	if plainCatalogAgent(key) {
		key = ""
	}
	return slices.Clone(heldOf("unserved-groups\x00"+key, func() []UnservedGroup {
		return slices.Clip(buildUnservedGroups(key))
	}))
}

func buildUnservedGroups(agent string) []UnservedGroup {
	entries := providerEntries()
	all := sharedGroupsIn(entries)
	if !slices.ContainsFunc(all, func(g Group) bool { return !g.Auto && !g.Hidden }) {
		return nil
	}
	cat := catalogKept(agent)
	shown, hidden := cat.shown, cat.hidden
	byGroup := func(list []Entry) map[string]Entry {
		m := make(map[string]Entry, len(list))
		for _, e := range list {
			if e.Group != "" {
				if _, dup := m[e.Group]; !dup {
					m[e.Group] = e
				}
			}
		}
		return m
	}
	shownBy, hiddenBy := byGroup(shown), byGroup(hidden)
	// read only for a group the agent's lists keep out
	listed := sync.OnceValue(func() map[string]bool {
		l, _ := ListedFor(agent)
		m := make(map[string]bool, len(l))
		for _, x := range l {
			if x.Group != "" {
				m[x.Group] = true
			}
		}
		return m
	})
	whys := sync.OnceValue(func() map[string]unservedWhy { return unservedWhys(entries) })
	_, only := PickedModels(agent)
	var out []UnservedGroup
	for _, g := range all {
		if g.Auto || g.Hidden {
			continue
		}
		u := UnservedGroup{Ref: GroupPrefix + g.ID, Name: g.Name}
		if e, ok := shownBy[g.ID]; ok {
			u.Icons = e.Icons
			out = append(out, u)
			continue
		}
		if e, ok := hiddenBy[g.ID]; ok {
			u.Icons = e.Icons
			switch {
			case !listed()[g.ID]:
				u.Why = WhyGroupNarrowed
			case only:
				u.Why = WhyGroupNotPicked
			default:
				u.Why = WhyGroupTakenOut
			}
			out = append(out, u)
			continue
		}
		w := whys()[g.ID]
		if w.why == "" {
			continue // a decision group: no agent's conversation
		}
		u.Icons, u.Why = w.icons, w.why
		out = append(out, u)
	}
	return out
}

type unservedWhy struct {
	icons []string
	why   string
}

func unservedWhys(entries []Entry) map[string]unservedWhy {
	return heldFrom("unserved-whys", entries, func(entries []Entry) map[string]unservedWhy {
		all := sharedGroupsIn(entries)
		served := map[string]bool{}
		for _, e := range groupEntries(entries) {
			if e.Group != "" {
				served[e.Group] = true
			}
		}
		idx := indexOfEntries(entries)
		gidx := buildGroupIndex(all)
		off := disabledNow()
		out := map[string]unservedWhy{}
		for _, g := range all {
			if g.Auto || g.Hidden || served[g.ID] {
				continue
			}
			icons, why := whyUnservedWith(entries, idx, gidx, off, g)
			out[g.ID] = unservedWhy{icons: icons, why: why}
		}
		return out
	})
}

// whyUnserved is why g, of the user's, has no entry in the catalog, and
// the icons of the providers its members name: "" when it is a decision
// group, which answers System One and is offered to no agent.
func whyUnserved(entries []Entry, all []Group, g Group) (icons []string, why string) {
	return whyUnservedWith(entries, indexOfEntries(entries), buildGroupIndex(all), disabledNow(), g)
}

func whyUnservedWith(entries []Entry, idx *entryIndex, gidx groupIndex, off func(pid, model string) bool, g Group) (icons []string, why string) {
	if g.Disabled {
		why = WhyGroupOff
	}
	if ms := membersFoundIndexed(entries, idx, gidx, g, off, nil); len(ms) > 0 {
		if DecisionGroup(ms) {
			return nil, ""
		}
		for _, m := range ms {
			if !slices.Contains(icons, m.Provider.Icon) {
				icons = append(icons, m.Provider.Icon)
			}
		}
		return icons, cmp.Or(why, WhyGroupNoServer)
	}
	find := idx.find
	unticked, turnedOff := false, false
	found, makers := 0, 0
	for _, id := range g.routes() {
		if IsGroupRef(id) {
			continue
		}
		model, _ := memberEffortIn(entries, id)
		p, m, ok := resolveInIndexed(entries, idx, model)
		if !ok {
			continue
		}
		if !slices.Contains(icons, p.Icon) {
			icons = append(icons, p.Icon)
		}
		// a group of image and video models is for the images and video
		// routes, offered to no agent's conversation (MakesOnly)
		if found++; makesOnlyIn(entries, find, p, m) != "" {
			makers++
			continue
		}
		// a model turned off is in no provider's entries, so it reads as
		// unticked too: asked first
		switch {
		case off(p.ID, m):
			turnedOff = true
		case unpicked(find, p, idx.spelling(entries, p.ID, m)):
			unticked = true
		}
	}
	switch {
	case why != "":
	case found > 0 && makers == found:
		return nil, ""
	case turnedOff:
		why = WhyGroupTurnedOff
	case unticked:
		why = WhyGroupUnticked
	default:
		why = WhyGroupNoServer
	}
	return icons, why
}
