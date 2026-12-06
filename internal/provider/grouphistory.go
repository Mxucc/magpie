package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/steady"
)

// A routing group's history: each version of it the user had, kept as
// git keeps a file's, so a change they regret goes back to any version
// before it (RestoreGroup) and two versions can be told apart (the
// Routing page diffs them). Every write of providers.json goes through
// store, so it records there what changed in each group: an edit in the
// editor, Smart edit, an import over it, a rename, a removal, and a
// change magpie made itself (fold, a provider renamed). An edit of the
// file by hand is seen as part of the next change magpie saves.

// GroupVersion is one version of a group.
type GroupVersion struct {
	// V numbers the group's versions, from 1, never reused.
	V  int       `json:"v"`
	At time.Time `json:"at"`
	// Kind is what made it: "before" (the group as it was before the
	// first change kept), "created", "changed", "renamed", "restored"
	// (From is the version gone back to), "removed" (Group is the last
	// it was) or "found" (a found group the user changed, given back to
	// magpie: Group is the one magpie found then).
	Kind  string `json:"kind"`
	From  int    `json:"from,omitempty"`
	Group Group  `json:"group"`
}

// historyKept is how many versions a group keeps, the oldest dropped
// first; historyGroups how many groups have a history, those changed
// longest ago dropped first.
const (
	historyKept   = 50
	historyGroups = 200
)

func historyPath() string { return appdir.Join(appdir.Config(), "group-history.json") }

type historyFile struct {
	Groups map[string][]GroupVersion `json:"groups"`
}

// histMu holds store's read of the groups before, its write and the
// record of what changed together, so two saves record in order.
var histMu sync.Mutex

// restoring are the groups RestoreGroup is saving, to the version each
// goes back to: the version recorded for it is "restored".
var restoring = struct {
	sync.Mutex
	to map[string]int
}{to: map[string]int{}}

// readHistory is the history file; missing is empty. One that can't be
// read is an error, never an empty history to write over.
func readHistory() (historyFile, error) {
	h := historyFile{Groups: map[string][]GroupVersion{}}
	b, err := steady.ReadFile(historyPath())
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(bytes.TrimPrefix(b, utf8BOM), &h); err != nil {
		return h, fmt.Errorf("%s can't be read (%v); magpie left it unchanged", historyPath(), err)
	}
	if h.Groups == nil {
		h.Groups = map[string][]GroupVersion{}
	}
	return h, nil
}

// storedGroups are the groups providers.json has now, for store to tell
// what its write changes; ok is false when the file is there and can't
// be read (nothing is recorded then).
func storedGroups() ([]Group, bool) {
	b, err := steady.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	return storedGroupsBytes(b)
}

func storedGroupsBytes(b []byte) ([]Group, bool) {
	var f struct {
		Groups []Group `json:"groups"`
	}
	if json.Unmarshal(bytes.TrimPrefix(b, utf8BOM), &f) != nil {
		return nil, false
	}
	return f.Groups, true
}

// sameVersion is whether two versions of a group are one: what the
// group is, not the state it is in, so switching it off or on, picking
// a manual group's model, or magpie noting the models it has seen is
// no new version (a version restored keeps those as they are).
func sameVersion(a, b Group) bool {
	if len(a.Rules) == 0 && len(b.Rules) == 0 && len(a.EffortMaps) == 0 && len(b.EffortMaps) == 0 {
		return a.ID == b.ID &&
			a.Name == b.Name &&
			a.Note == b.Note &&
			(a.Members == nil) == (b.Members == nil) &&
			slices.Equal(a.Members, b.Members) &&
			slices.Equal(a.Match, b.Match) &&
			slices.Equal(a.Placed, b.Placed) &&
			a.Routing == b.Routing &&
			a.Affinity == b.Affinity &&
			a.Sink == b.Sink &&
			a.NoSink == b.NoSink &&
			a.FirstToken == b.FirstToken &&
			a.Patience == b.Patience &&
			slices.Equal(a.Off, b.Off) &&
			a.Review == b.Review &&
			a.Classifier == b.Classifier &&
			slices.Equal(a.ClassifierMore, b.ClassifierMore) &&
			(a.IntentSure == nil) == (b.IntentSure == nil) &&
			(a.IntentSure == nil || *a.IntentSure == *b.IntentSure) &&
			a.ClassifyPrompt == b.ClassifyPrompt &&
			a.ClassifyImage == b.ClassifyImage &&
			a.Effort == b.Effort &&
			a.Context == b.Context &&
			a.Compact == b.Compact &&
			slices.Equal(a.Levels, b.Levels) &&
			slices.Equal(a.Fast, b.Fast) &&
			slices.Equal(a.Ultra, b.Ultra) &&
			maps.Equal(a.Weights, b.Weights) &&
			a.Family == b.Family &&
			a.Unlists == b.Unlists &&
			slices.Equal(a.Accounts, b.Accounts) &&
			slices.Equal(a.Keys, b.Keys) &&
			a.Redact == b.Redact &&
			a.Auto == b.Auto &&
			a.Hidden == b.Hidden &&
			a.Template == b.Template
	}
	return bytes.Equal(versionBytes(a), versionBytes(b))
}

func versionBytes(g Group) []byte {
	g.Disabled, g.Pick, g.RoutedAt, g.Seen, g.Former, g.Matched = false, "", time.Time{}, nil, nil, nil
	b, _ := json.Marshal(g)
	return b
}

// asVersion is a group as a version keeps it: what Save takes, without
// the state sameVersion leaves out.
func asVersion(g Group) Group {
	g = cloneGroup(g)
	g.Disabled, g.Pick, g.RoutedAt, g.Seen, g.Former, g.Matched, g.Hidden = false, "", time.Time{}, nil, nil, nil, false
	return g
}

// recordGroups adds a version for each group whose write (was → now,
// both as stored) changed it. A history that can't be read or written
// leaves the save as it is: the history is a help, the group the user's.
func recordGroups(was, now []Group) {
	// Fast path for provider saves and group switches where stored group
	// definitions stay in place without any version-worthy change.
	if len(was) == len(now) {
		same := true
		for i := range was {
			if was[i].Hidden != now[i].Hidden {
				same = false
				break
			}
			if !was[i].Hidden && !sameVersion(was[i], now[i]) {
				same = false
				break
			}
		}
		if same {
			return
		}
	}
	before, after := make(map[string]Group, len(was)), make(map[string]Group, len(now))
	for _, g := range was {
		if !g.Hidden {
			before[g.ID] = g
		}
	}
	for _, g := range now {
		if !g.Hidden {
			after[g.ID] = g
		}
	}
	var diffIDs []string
	for id, g := range after {
		if o, ok := before[id]; !ok || !sameVersion(o, g) {
			diffIDs = append(diffIDs, id)
		}
	}
	removedAny := false
	for id := range before {
		if _, ok := after[id]; !ok {
			removedAny = true
			break
		}
	}
	if len(diffIDs) == 0 && !removedAny {
		return
	}
	h, err := readHistory()
	if err != nil {
		return
	}
	at := time.Now().UTC()
	add := func(id, kind string, from int, g Group) {
		vs := h.Groups[id]
		v := 1
		if n := len(vs); n > 0 {
			v = vs[n-1].V + 1
		}
		h.Groups[id] = append(vs, GroupVersion{V: v, At: at, Kind: kind, From: from, Group: asVersion(g)})
	}
	renamedFrom := map[string]bool{}
	sort.Strings(diffIDs)
	for _, id := range diffIDs {
		g := after[id]
		o, had := before[id]
		kind := "changed"
		if !had {
			kind = "created"
			// renamed: the id it had before, gone now, gives its
			// history and the version it was
			for _, old := range slices.Backward(g.Former) {
				if p, ok := before[old]; ok {
					if _, still := after[old]; !still {
						o, had, kind, renamedFrom[old] = p, true, "renamed", true
						if len(h.Groups[id]) == 0 {
							h.Groups[id] = h.Groups[old]
						}
						delete(h.Groups, old)
						break
					}
				}
			}
		}
		restoring.Lock()
		to, back := restoring.to[id]
		restoring.Unlock()
		if back {
			kind = "restored"
		}
		if had && len(h.Groups[id]) == 0 {
			add(id, "before", 0, o)
		}
		if back {
			add(id, kind, to, g)
		} else {
			add(id, kind, 0, g)
		}
	}
	for id, o := range before {
		if _, ok := after[id]; !ok && !renamedFrom[id] {
			if len(h.Groups[id]) == 0 {
				add(id, "before", 0, o)
			}
			// given back to magpie (RefindGroup): what it is now is the
			// group magpie finds, the user's version the one before
			refinding.Lock()
			found, back := refinding.to[id]
			refinding.Unlock()
			if back {
				add(id, "found", 0, found)
				continue
			}
			add(id, "removed", 0, o)
		}
	}
	for id, vs := range h.Groups {
		if len(vs) > historyKept {
			h.Groups[id] = slices.Clone(vs[len(vs)-historyKept:])
		}
	}
	if len(h.Groups) > historyGroups {
		type last struct {
			id string
			at time.Time
		}
		var ls []last
		for id, vs := range h.Groups {
			ls = append(ls, last{id, vs[len(vs)-1].At})
		}
		sort.Slice(ls, func(i, j int) bool { return ls[i].at.Before(ls[j].at) })
		for _, l := range ls[:len(ls)-historyGroups] {
			delete(h.Groups, l.id)
		}
	}
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return
	}
	_ = writePrivateQuiet(historyPath(), append(b, '\n'))
}

// GroupHistory is the versions kept of a group, oldest first: empty
// until the first change magpie saves of it.
func GroupHistory(id string) ([]GroupVersion, error) {
	h, err := readHistory()
	if err != nil {
		return nil, err
	}
	vs := h.Groups[id]
	if vs == nil {
		vs = []GroupVersion{}
	}
	return vs, nil
}

// RestoreGroup saves the group as its version v was: a new version,
// "restored", so going back is itself in the history and can be undone.
// Whether it is switched on, and a manual group's pick when the version
// still has that model, stay as they are now.
func RestoreGroup(id string, v int) error {
	vs, err := GroupHistory(id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(vs, func(x GroupVersion) bool { return x.V == v })
	if i < 0 {
		return fmt.Errorf("%s has no version %d", id, v)
	}
	// magpie's found group: given back to magpie, which follows what it
	// finds from then on, rather than saved as the user's copy of it
	if vs[i].Kind == "found" {
		return RefindGroup(id)
	}
	g := cloneGroup(vs[i].Group)
	g.ID = id
	for _, cur := range load().Groups {
		if cur.ID == id && !cur.Hidden && slices.Contains(g.Members, cur.Pick) {
			g.Pick = cur.Pick
		}
	}
	restoring.Lock()
	restoring.to[id] = v
	restoring.Unlock()
	defer func() {
		restoring.Lock()
		delete(restoring.to, id)
		restoring.Unlock()
	}()
	return SaveGroup(g)
}
