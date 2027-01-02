// Package people decides which IDs belong to the same person, by PostHog's rules.
//
// A person has one ID at first. When someone logs in, the app says which anonymous ID they
// had until then, and that ID joins the person of the known one.
package people

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
)

// Events that say that two IDs are the same person.
const (
	Identify = "$identify"
	Alias    = "$create_alias"
)

// MaxIDBytes is the longest distinct_id that an event can have.
const MaxIDBytes = 200

// Login says that Other belongs to the person of Known.
type Login struct {
	ProjectID    int64
	Known, Other string
}

// ParseLogin reads the login out of an event. It returns false if the event names no second
// ID, as when a client only sets a user's properties.
func ParseLogin(projectID int64, event, distinctID string, properties []byte) (Login, bool) {
	var p struct {
		Anonymous jsontext.Value `json:"$anon_distinct_id"`
		Alias     jsontext.Value `json:"alias"`
	}
	if json.Unmarshal(properties, &p) != nil {
		return Login{}, false
	}
	other := p.Anonymous
	if event == Alias {
		other = p.Alias
	}
	l := Login{ProjectID: projectID, Known: distinctID}
	switch other.Kind() {
	case '"':
		if json.Unmarshal(other, &l.Other) != nil {
			return Login{}, false
		}
	case '0': // a number, which clients send for numeric user IDs
		l.Other = other.String()
	default:
		return Login{}, false
	}
	return l, true
}

// Result is what a login did.
type Result string

const (
	Merged    Result = "merged"
	Unchanged Result = "unchanged" // both IDs were the same person already
	// The other ID belongs to someone who has logged in. Two known users never merge, or
	// everyone who shares a computer would become one person.
	RefusedKnown Result = "refused_known"
	// One of the IDs is a placeholder such as "null", which many people have.
	RefusedID Result = "refused_id"
)

// PostHog's lists. The first one is refused in any case, such as "Guest".
var (
	placeholders = []string{"anonymous", "guest", "distinctid", "distinct_id", "id", "not_authenticated",
		"email", "undefined", "true", "false"}
	exactPlaceholders = []string{"[object Object]", "NaN", "None", "none", "null", "0", "$posthog_cookieless"}
)

func usable(id string) bool {
	if len(id) > MaxIDBytes || strings.TrimSpace(id) == "" || strings.Contains(id, "\x00") {
		return false
	}
	for _, quote := range []string{`"`, `'`} {
		if inner, ok := strings.CutPrefix(id, quote); ok && strings.HasSuffix(inner, quote) {
			id = strings.TrimSuffix(inner, quote)
			break
		}
	}
	return !slices.Contains(placeholders, strings.ToLower(id)) && !slices.Contains(exactPlaceholders, id)
}

// ID is a distinct_id in one project.
type ID struct {
	ProjectID  int64
	DistinctID string
}

// Link says which person an ID belongs to. A person is named after their first ID, whose
// link leads to itself. Only that link says whether the person is known.
type Link struct {
	ID
	Person string
	Known  bool
}

type person struct {
	name  string
	known bool
	ids   []string
}

// People holds the persons that some logins are about.
type People struct {
	of      map[ID]*person
	changed map[ID]bool
}

// New starts from links that are stored already. For every person in them, all links must be
// there.
func New(stored []Link) *People {
	p := &People{of: map[ID]*person{}, changed: map[ID]bool{}}
	for _, l := range stored {
		who := p.get(ID{l.ProjectID, l.Person})
		if l.DistinctID == l.Person {
			who.known = l.Known
			continue
		}
		who.ids = append(who.ids, l.DistinctID)
		p.of[l.ID] = who
	}
	return p
}

func (p *People) get(id ID) *person {
	who := p.of[id]
	if who == nil {
		who = &person{name: id.DistinctID, ids: []string{id.DistinctID}}
		p.of[id] = who
	}
	return who
}

// MarkKnown remembers that the known ID of a login that was applied before has logged in.
func (p *People) MarkKnown(l Login) {
	if l.Known == l.Other || !usable(l.Known) || !usable(l.Other) {
		return
	}
	if who := p.get(ID{l.ProjectID, l.Known}); !who.known {
		who.known = true
		p.changed[ID{l.ProjectID, who.name}] = true
	}
}

// Apply merges two persons if the rules allow it. The order of logins matters: the first
// one to claim an anonymous ID gets it.
func (p *People) Apply(l Login) Result {
	if l.Known == l.Other {
		return Unchanged
	}
	if !usable(l.Known) || !usable(l.Other) {
		return RefusedID
	}
	knownID, otherID := ID{l.ProjectID, l.Known}, ID{l.ProjectID, l.Other}
	p.MarkKnown(l)
	known, other := p.get(knownID), p.get(otherID)
	switch {
	case known == other:
		return Unchanged
	case other.known:
		return RefusedKnown
	}
	for _, id := range other.ids {
		moved := ID{l.ProjectID, id}
		p.of[moved] = known
		p.changed[moved] = true
	}
	known.ids = append(known.ids, other.ids...)
	return Merged
}

// Changed returns the links that differ from the stored ones.
func (p *People) Changed() []Link {
	links := make([]Link, 0, len(p.changed))
	for id := range p.changed {
		who := p.of[id]
		links = append(links, Link{ID: id, Person: who.name, Known: who.known && who.name == id.DistinctID})
	}
	return links
}
