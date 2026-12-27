package bench

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math/bits"
	"slices"
	"time"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

const (
	breakdownLimit = 10
	timelineLimit  = 100
	weeks          = 13 // the first is cut short by firstDay
)

// Check is one query with the answer it must return.
type Check struct {
	Name    string         `json:"name"`
	Project int64          `json:"project_id"`
	ReadKey string         `json:"read_key"`
	Request jsontext.Value `json:"request"`
	Want    jsontext.Value `json:"want"`
}

// answers collects what the queries should return while events are generated. It
// shares no code with the server's SQL, so the two can check each other.
type answers struct {
	// counts is indexed by project, event name, country and day.
	counts [projectCount][][][days]int64
	// browsers is the same with browsers instead of countries.
	browsers [projectCount][][][days]int64
	// person returns the user whom a user's events belong to.
	person func(user int) int
	// active holds one bit per person with any event, by project and week.
	active [projectCount][weeks][]uint64
	// signedUp is the same for people who signed up, for the first time or again.
	signedUp [projectCount][weeks][]uint64
	funnels  []*funnel
	// latest holds the last events of a few users in each project, and of one person.
	latest [projectCount]map[int][]timelineEvent
}

// busyPerson is the key in latest of the person that the busiest user is.
const busyPerson = -1

type timelineEvent struct {
	uuid       string
	name       string
	timestamp  time.Time
	properties jsontext.Value
}

// newAnswers expects the logins of eachLogin if logins is set.
func newAnswers(g *Generator, logins bool) *answers {
	a := &answers{person: func(user int) int { return user }, funnels: newFunnels(g.userCounts())}
	if logins {
		a.person = personOf
	}
	for p := range projectCount {
		a.counts[p] = make([][][days]int64, len(eventNames))
		a.browsers[p] = make([][][days]int64, len(eventNames))
		for n := range a.counts[p] {
			a.counts[p][n] = make([][days]int64, len(countries)+1)
			a.browsers[p][n] = make([][days]int64, len(browsers))
		}
		users := len(g.users[p])
		for w := range weeks {
			a.active[p][w] = make([]uint64, users/64+1)
			a.signedUp[p][w] = make([]uint64, users/64+1)
		}
		// The busiest user, one in the middle and the quietest.
		a.latest[p] = map[int][]timelineEvent{0: nil, users / 2: nil, users - 1: nil, busyPerson: nil}
	}
	return a
}

func (a *answers) add(e *Event) {
	day := int(e.Timestamp.Sub(firstDay) / (24 * time.Hour))
	a.counts[e.Project][e.Name][e.Country][day]++
	a.browsers[e.Project][e.Name][e.Browser][day]++
	person, week := a.person(e.User), (day+1)/7 // firstDay is a Tuesday
	a.active[e.Project][week][person/64] |= 1 << (person % 64)
	if e.Name == signedUp {
		a.signedUp[e.Project][week][person/64] |= 1 << (person % 64)
	}
	for _, f := range a.funnels {
		f.add(e.Project, person, e.Name, e.Timestamp.Sub(firstDay))
	}
	a.addLatest(e, e.User)
	if person == a.person(0) {
		a.addLatest(e, busyPerson)
	}
}

var signedUp = nameIndex("signed_up")

func (a *answers) addLatest(e *Event, key int) {
	if events, ok := a.latest[e.Project][key]; ok {
		// Events come in time order, so only the last ones are needed.
		if len(events) > 2*timelineLimit {
			events = slices.Delete(events, 0, len(events)-timelineLimit)
		}
		a.latest[e.Project][key] = append(events, timelineEvent{e.UUID.String(), eventNames[e.Name],
			e.Timestamp, slices.Clone(e.Properties)})
	}
}

type object = map[string]any

// checks returns every query with its answer. ids and keys are those of the
// projects in the database.
func (a *answers) checks(ids [projectCount]int64, keys [projectCount]string) ([]Check, error) {
	var checks []Check
	var failed error
	for p := range projectCount {
		add := func(name string, query, want object) {
			request, err1 := json.Marshal(object{"query": query}, json.Deterministic(true))
			answer, err2 := json.Marshal(want, json.Deterministic(true))
			failed = cmp.Or(failed, err1, err2)
			checks = append(checks, Check{name, ids[p], keys[p], request, answer})
		}
		// The whole range, and only its last week.
		for _, r := range []struct {
			name string
			from int
		}{{"90d", 0}, {"7d", days - 7}} {
			// A common event name and a rare one.
			for _, n := range []int{0, len(eventNames) - 1} {
				label := fmt.Sprintf("%s/%s", r.name, eventNames[n])
				add("trend/"+label, trendRequest(r.from, eventNames[n], "total", "day"), a.trend(p, n, r.from))
				add("breakdown/"+label, breakdownRequest(r.from, eventNames[n], "country"),
					breakdown(a.counts[p][n], append(slices.Clone(countries), postgres.NoValue), r.from))
				add("browsers/"+label, breakdownRequest(r.from, eventNames[n], "browser"),
					breakdown(a.browsers[p][n], browsers, r.from))
			}
			add("unique_users/"+r.name, trendRequest(r.from, nil, "dau", "week"), a.uniqueUsers(p, r.from))
			add("retention/"+r.name, retentionRequest(r.from), a.retention(p, r.from))
		}
		for _, f := range a.funnels {
			add(f.name, f.request(), f.answer(p))
		}
		users := make([]int, 0, len(a.latest[p]))
		for user := range a.latest[p] {
			if user != busyPerson {
				users = append(users, user)
			}
		}
		slices.Sort(users)
		timeline := func(name, filter string, value any, key int) {
			add(name, object{
				"kind":   "EventsQuery",
				"select": []string{"uuid", "event", "timestamp", "properties"},
				filter:   value,
				"after":  firstDay.Add(-time.Second),
				"before": firstDay.AddDate(0, 0, days),
				"limit":  timelineLimit,
			}, a.timeline(p, key))
		}
		for i, user := range users {
			timeline("timeline/"+[]string{"busy", "middle", "quiet"}[i], "properties", []object{{"key": "distinct_id",
				"type": "event_metadata", "operator": "exact", "value": distinctID(user)}}, user)
		}
		timeline("person_timeline/busy", "personId", distinctID(0), busyPerson)
	}
	return checks, failed
}

func dayName(day int) string { return firstDay.AddDate(0, 0, day).Format(time.DateOnly) }

func trendRequest(from int, event any, math, interval string) object {
	return object{
		"kind":      "TrendsQuery",
		"interval":  interval,
		"dateRange": object{"date_from": dayName(from), "date_to": dayName(days - 1)},
		"series":    []object{{"kind": "EventsNode", "event": event, "math": math}},
	}
}

func breakdownRequest(from int, event, property string) object {
	q := trendRequest(from, event, "total", "day")
	q["trendsFilter"] = object{"display": "ActionsBarValue"}
	q["breakdownFilter"] = object{"breakdown": property, "breakdown_type": "event",
		"breakdown_limit": breakdownLimit, "breakdown_hide_other_aggregation": true}
	return q
}

func line(label string, names []string, data []int64) object {
	var sum int64
	for _, n := range data {
		sum += n
	}
	return object{"hasMore": false, "results": []object{
		{"label": label, "count": sum, "days": names, "data": data}}}
}

func (a *answers) trend(project, name, from int) object {
	var names []string
	var data []int64
	for day := from; day < days; day++ {
		var n int64
		for country := range a.counts[project][name] {
			n += a.counts[project][name][country][day]
		}
		names, data = append(names, dayName(day)), append(data, n)
	}
	return line(eventNames[name], names, data)
}

func (a *answers) uniqueUsers(project, from int) object {
	var names []string
	var data []int64
	for week := (from + 1) / 7; week < weeks; week++ {
		n := 0
		for _, word := range a.active[project][week] {
			n += bits.OnesCount64(word)
		}
		names, data = append(names, dayName(week*7-1)), append(data, int64(n))
	}
	return line("All events", names, data)
}

// breakdown takes the daily counts of each value.
func breakdown(counts [][days]int64, values []string, from int) object {
	type row struct {
		value string
		total int64
	}
	var rows []row
	for i, value := range values {
		r := row{value: value}
		for _, n := range counts[i][from:] {
			r.total += n
		}
		if r.total > 0 {
			rows = append(rows, r)
		}
	}
	slices.SortFunc(rows, func(x, y row) int {
		return cmp.Or(cmp.Compare(y.total, x.total), cmp.Compare(x.value, y.value))
	})
	results := []object{}
	for _, r := range rows[:min(len(rows), breakdownLimit)] {
		results = append(results, object{"label": r.value, "breakdown_value": r.value,
			"aggregated_value": r.total, "count": 0, "data": []int{}, "days": []string{}})
	}
	return object{"hasMore": len(rows) > breakdownLimit, "results": results}
}

func (a *answers) timeline(project, key int) object {
	events := a.latest[project][key]
	results := [][]any{}
	for i := len(events) - 1; i >= 0 && len(results) < timelineLimit; i-- {
		e := events[i]
		results = append(results, []any{e.uuid, e.name, e.timestamp, e.properties})
	}
	return object{"columns": []string{"uuid", "event", "timestamp", "properties"}, "results": results,
		"hasMore": len(events) > timelineLimit, "limit": timelineLimit, "offset": 0}
}
