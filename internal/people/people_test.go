package people

import (
	"cmp"
	"slices"
	"strings"
	"testing"
)

func TestParseLogin(t *testing.T) {
	for _, c := range []struct{ event, properties, other string }{
		{Identify, `{"$anon_distinct_id": "anon-7", "alias": "x"}`, "anon-7"},
		{Identify, `{"$anon_distinct_id": 17}`, "17"},
		{Alias, `{"$anon_distinct_id": "x", "alias": "ann@home"}`, "ann@home"},
		{Identify, `{"alias": "x"}`, ""},
		{Identify, `{"$anon_distinct_id": null}`, ""},
		{Identify, `{"$anon_distinct_id": {"a": 1}}`, ""},
		{Identify, `{"$set": {"plan": "pro"}}`, ""},
	} {
		l, ok := ParseLogin(3, c.event, "ann", []byte(c.properties))
		if ok != (c.other != "") || ok && l != (Login{3, "ann", c.other}) {
			t.Errorf("%s %s gave %v, %t", c.event, c.properties, l, ok)
		}
	}
}

// links returns "id>person" for every link that is stored, sorted. A known person has a star.
func links(p *People) string {
	all := p.Changed()
	slices.SortFunc(all, func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.DistinctID, b.DistinctID))
	})
	var s []string
	for _, l := range all {
		star := ""
		if l.Known {
			star = "*"
		}
		s = append(s, l.DistinctID+">"+l.Person+star)
	}
	return strings.Join(s, " ")
}

func TestApply(t *testing.T) {
	type step struct {
		known, other string
		want         Result
	}
	for name, c := range map[string]struct {
		steps []step
		want  string
	}{
		"an anonymous ID joins": {[]step{{"ann", "a1", Merged}, {"ann", "a1", Unchanged}}, "a1>ann ann>ann*"},
		"several devices":       {[]step{{"ann", "a1", Merged}, {"ann", "a2", Merged}}, "a1>ann a2>ann ann>ann*"},
		"a shared computer":     {[]step{{"ann", "a1", Merged}, {"bob", "a1", RefusedKnown}}, "a1>ann ann>ann* bob>bob*"},
		"two known users":       {[]step{{"ann", "a1", Merged}, {"bob", "b1", Merged}, {"ann", "bob", RefusedKnown}}, "a1>ann ann>ann* b1>bob bob>bob*"},
		// The person keeps the name of the ID that the second one joins.
		"a chain": {[]step{{"a1", "a0", Merged}, {"ann", "a1", RefusedKnown}}, "a0>a1 a1>a1* ann>ann*"},
		// A login with an ID that joined someone else is a login of that person.
		"through a joined ID": {[]step{{"ann", "a1", Merged}, {"a1", "a2", Merged}}, "a1>ann a2>ann ann>ann*"},
		"placeholders": {[]step{{"ann", "null", RefusedID}, {"ann", "Guest", RefusedID}, {"undefined", "a1", RefusedID},
			{"ann", `"none"`, RefusedID}, {"ann", "'none'", RefusedID}, {"ann", " ", RefusedID}, {"ann", strings.Repeat("x", 201), RefusedID}}, ""},
		"a quote on one side is part of the ID": {[]step{{"ann", `"none`, Merged}}, `"none>ann ann>ann*`},
		"itself":                                {[]step{{"ann", "ann", Unchanged}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			// All at once, and with everything stored and read again after each login.
			together, stored := New(nil), map[ID]Link{}
			for i, s := range c.steps {
				l := Login{1, s.known, s.other}
				if got := together.Apply(l); got != s.want {
					t.Errorf("login %d together: %s, want %s", i, got, s.want)
				}
				var all []Link
				for _, link := range stored {
					all = append(all, link)
				}
				alone := New(all)
				if got := alone.Apply(l); got != s.want {
					t.Errorf("login %d alone: %s, want %s", i, got, s.want)
				}
				for _, link := range alone.Changed() {
					stored[link.ID] = link
				}
			}
			if got := links(together); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
			again := &People{of: map[ID]*person{}, changed: map[ID]bool{}}
			for id, link := range stored {
				again.changed[id] = true
				again.of[id] = &person{name: link.Person, known: link.Known}
			}
			if got := links(again); got != c.want {
				t.Errorf("stored %s, want %s", got, c.want)
			}
		})
	}
}

// The same IDs in two projects are different people.
func TestProjectsAreSeparate(t *testing.T) {
	p := New(nil)
	p.Apply(Login{1, "ann", "a1"})
	if got := p.Apply(Login{2, "bob", "a1"}); got != Merged {
		t.Errorf("got %s", got)
	}
}
