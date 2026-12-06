package provider

import (
	"strings"
	"sync"
)

// entryIndex indexes an Entry slice once so repeated member, model and
// spelling lookups run in O(1) instead of scanning every provider's models
// per group member.
type entryIndex struct {
	lastBy        map[[2]string]int
	firstByID     map[string]int
	firstByModel  map[string]int
	firstByLower  map[[2]string]string
	altByLower    map[[2]string]string
	hasNonASCIIID bool
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func buildEntryIndex(entries []Entry) *entryIndex {
	n := len(entries)
	idx := &entryIndex{
		lastBy:       make(map[[2]string]int, n),
		firstByID:    make(map[string]int, n),
		firstByModel: make(map[string]int, n/2+1),
		firstByLower: make(map[[2]string]string, n),
	}
	for i := range entries {
		e := &entries[i]
		idx.lastBy[[2]string{e.Provider.ID, e.Model}] = i
		if _, ok := idx.firstByID[e.ID]; !ok {
			idx.firstByID[e.ID] = i
		}
		if _, ok := idx.firstByModel[e.Model]; !ok {
			idx.firstByModel[e.Model] = i
		}
		if !idx.hasNonASCIIID && !isASCIIString(e.Model) {
			idx.hasNonASCIIID = true
		}
		lk := [2]string{e.Provider.ID, strings.ToLower(e.Model)}
		if first, ok := idx.firstByLower[lk]; !ok {
			idx.firstByLower[lk] = e.Model
		} else if first != e.Model {
			if idx.altByLower == nil {
				idx.altByLower = make(map[[2]string]string)
			}
			if _, ok := idx.altByLower[lk]; !ok {
				idx.altByLower[lk] = e.Model
			}
		}
	}
	return idx
}

func indexOfEntries(entries []Entry) *entryIndex {
	return heldFrom("entry index", entries, buildEntryIndex)
}

func (idx *entryIndex) find(pid, model string) int {
	if i, ok := idx.lastBy[[2]string{pid, model}]; ok {
		return i
	}
	return -1
}

func (idx *entryIndex) hasModelOrID(id string) bool {
	if _, ok := idx.firstByID[id]; ok {
		return true
	}
	_, ok := idx.firstByModel[id]
	return ok
}

func (idx *entryIndex) spelling(entries []Entry, pid, m string) string {
	if !idx.hasNonASCIIID && isASCIIString(m) {
		lk := [2]string{pid, strings.ToLower(m)}
		if first, ok := idx.firstByLower[lk]; ok {
			if first != m {
				return first
			}
			if alt, ok := idx.altByLower[lk]; ok {
				return alt
			}
		}
		return m
	}
	for i := range entries {
		if e := &entries[i]; e.Provider.ID == pid && e.Model != m && strings.EqualFold(e.Model, m) {
			return e.Model
		}
	}
	return m
}

// providerIndex indexes sharedAll() in lookIn's exact three-tier order:
// ID, lowercase Name, then Was.
type providerIndex struct {
	all    []Provider
	byID   map[string]int
	byName map[string]int
	byWas  map[string]int
}

func sharedProviderIndex() *providerIndex {
	return heldOf("provider index", func() *providerIndex {
		all := sharedAll()
		n := len(all)
		idx := &providerIndex{
			all:    all,
			byID:   make(map[string]int, n),
			byName: make(map[string]int, n),
		}
		for i := range all {
			p := &all[i]
			if _, ok := idx.byID[p.ID]; !ok {
				idx.byID[p.ID] = i
			}
			if ln := strings.ToLower(p.Name); ln != "" {
				if _, ok := idx.byName[ln]; !ok {
					idx.byName[ln] = i
				}
			}
			for _, w := range p.Was {
				if idx.byWas == nil {
					idx.byWas = make(map[string]int)
				}
				if _, ok := idx.byWas[w]; !ok {
					idx.byWas[w] = i
				}
			}
		}
		return idx
	})
}

func (idx *providerIndex) look(id string) *Provider {
	q := strings.ToLower(strings.TrimSpace(id))
	if q == "" {
		return nil
	}
	if i, ok := idx.byID[q]; ok {
		return &idx.all[i]
	}
	if i, ok := idx.byName[q]; ok {
		return &idx.all[i]
	}
	if idx.byWas != nil {
		if i, ok := idx.byWas[q]; ok {
			return &idx.all[i]
		}
	}
	return nil
}

// groupIndex indexes a Group slice by non-hidden ID and Former IDs so nested
// group walks and GroupFinder lookups run in O(1).
type groupIndex struct {
	all      []Group
	byID     map[string]int
	byFormer map[string]int
}

func buildGroupIndex(all []Group) groupIndex {
	idx := groupIndex{
		all:  all,
		byID: make(map[string]int, len(all)),
	}
	for i := range all {
		g := &all[i]
		if g.Hidden {
			continue
		}
		if _, ok := idx.byID[g.ID]; !ok {
			idx.byID[g.ID] = i
		}
		for _, f := range g.Former {
			if idx.byFormer == nil {
				idx.byFormer = make(map[string]int)
			}
			if _, ok := idx.byFormer[f]; !ok {
				idx.byFormer[f] = i
			}
		}
	}
	return idx
}

func (idx groupIndex) groupOf(id string) (Group, bool) {
	if i, ok := idx.byID[id]; ok {
		return idx.all[i], true
	}
	return Group{}, false
}

func (idx groupIndex) routedOf(id string) (Group, bool) {
	if g, ok := idx.groupOf(id); ok {
		return g, true
	}
	if idx.byFormer != nil {
		if i, ok := idx.byFormer[id]; ok {
			return idx.all[i], true
		}
	}
	return Group{}, false
}

type cachedRule struct {
	r   rule
	err error
}

var compiledRules sync.Map
