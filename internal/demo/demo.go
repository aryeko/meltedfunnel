// Package demo makes up the events of a small app, so that the charts have something to
// show before anyone sends real ones. People find the app, some of them sign up, fewer
// create a project and order, and most slowly stop coming back.
package demo

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/aryeko/meltedfunnel/internal/people"
	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Weeks is how many weeks the events cover. The last one is the current one.
const Weeks = 26

// Later signups come back more often, as if the app's first screens were improved here.
const improvedWeek = 14

const (
	minute = time.Minute
	day    = 24 * time.Hour
)

// choice is a value and how often it is picked, relative to the others.
type choice struct {
	value  string
	weight int
}

var (
	countries = []choice{{"US", 30}, {"DE", 14}, {"GB", 12}, {"IN", 11}, {"FR", 8}, {"BR", 7}, {"CA", 6}, {"NL", 5}, {"JP", 4}, {"IL", 3}}
	desktops  = []choice{{"Chrome", 62}, {"Safari", 17}, {"Firefox", 11}, {"Edge", 10}}
	phones    = []choice{{"Safari", 54}, {"Chrome", 46}}
	referrers = []choice{{"google.com", 40}, {"", 28}, {"github.com", 16}, {"news.ycombinator.com", 9}, {"reddit.com", 7}}
	landings  = []choice{{"/", 55}, {"/pricing", 18}, {"/docs", 15}, {"/blog", 12}}
	appPages  = []choice{{"/projects", 45}, {"/projects/board", 35}, {"/reports", 13}, {"/settings", 7}}
	// hours is when people are active, in UTC.
	hours = []int{2, 1, 1, 1, 1, 2, 4, 7, 10, 12, 12, 11, 11, 13, 14, 14, 13, 11, 9, 8, 7, 6, 5, 3}
	// returning is how many of a hundred people are active in each week after they signed
	// up. Later weeks are like the last one.
	returning = []int{58, 43, 35, 30, 26, 23, 21, 19, 18, 17, 16, 15}
)

// generator works with whole numbers only, because rounding of fractions can differ between
// processors.
type generator struct {
	rng    *rand.Rand
	start  time.Time // a Monday
	now    time.Time
	users  int
	events []*postgres.Event
}

// Events returns the events of the weeks up to now, in time order, without a project. On the
// same day it returns the same ones, and later in the day also those that happened since.
func Events(now time.Time) []*postgres.Event {
	now = now.UTC()
	today := now.Truncate(day)
	g := &generator{
		rng:   rand.New(rand.NewPCG(uint64(today.Unix()), 0)),
		start: postgres.WeekOf(today).AddDate(0, 0, -7*(Weeks-1)),
		now:   now,
	}
	for date := g.start; !date.After(today); date = date.Add(day) {
		age := int(date.Sub(g.start) / day)
		visitors := 70 + age*9/10 // the app grows
		if weekday := date.Weekday(); weekday == time.Saturday || weekday == time.Sunday {
			visitors = visitors * 55 / 100
		}
		for range visitors * (88 + g.rng.IntN(25)) / 100 {
			g.visitor(date)
		}
	}
	slices.SortStableFunc(g.events, func(a, b *postgres.Event) int { return a.Timestamp.Compare(b.Timestamp) })
	return g.events
}

// device is what a person uses. Its ID is all the app knows before they log in.
type device struct {
	id, properties string
	mobile         bool
}

func (g *generator) device(country string, mobile bool) device {
	kind, browsers, system := "Desktop", desktops, g.pick([]choice{{"Windows", 48}, {"macOS", 40}, {"Linux", 12}})
	if mobile {
		kind, browsers = "Mobile", phones
	}
	browser := g.pick(browsers)
	switch {
	case mobile && browser == "Safari":
		system = "iOS"
	case mobile:
		system = "Android"
	case browser == "Safari":
		system = "macOS"
	}
	return device{
		id:     fmt.Sprintf("anon-%016x", g.rng.Uint64()),
		mobile: mobile,
		properties: fmt.Sprintf(`"country":%q,"browser":%q,"os":%q,"device_type":%q`,
			country, browser, system, kind),
	}
}

// visitor adds everything that one person does, from the first visit on this day.
func (g *generator) visitor(date time.Time) {
	country := g.pick(countries)
	d := g.device(country, g.percent(34))
	at := g.timeOn(date)
	referrer := fmt.Sprintf(`"referrer":%q`, g.pick(referrers))
	at = g.browse(d.id, d, at, landings, 1+g.rng.IntN(4), referrer)

	// Some decide only on a later visit. Signing up is harder on a phone.
	chance := 21
	if d.mobile {
		chance = 11
	}
	if !g.percent(chance) {
		if g.percent(18) {
			g.browse(d.id, d, g.timeOn(date.Add(g.days(1, 12))), landings, 1+g.rng.IntN(3), "")
		}
		return
	}
	if g.percent(35) {
		date = date.Add(g.days(1, 6))
		at = g.browse(d.id, d, g.timeOn(date), landings, 1+g.rng.IntN(3), "")
	}
	g.users++
	user := fmt.Sprintf("user_%d", g.users)
	g.add("page_viewed", d.id, d, at, `"path":"/signup"`)
	at = at.Add(g.between(minute/2, 3*minute))
	g.login(user, d, at)
	g.add("signed_up", user, d, at.Add(time.Second), "")
	at = g.browse(user, d, at.Add(10*time.Second), appPages, 1+g.rng.IntN(4), "")

	created := g.percent(61)
	if created {
		if g.percent(40) {
			at = g.browse(user, d, g.timeOn(date.Add(g.days(1, 4))), appPages, 2, "")
		}
		g.add("project_created", user, d, at, "")
		if g.percent(36) {
			bought := g.browse(user, d, g.timeOn(date.Add(g.days(1, 11))), []choice{{"/pricing", 1}}, 1, "")
			plan := g.pick([]choice{{"Team", 68}, {"Business", 32}})
			g.add("order_completed", user, d, bought, fmt.Sprintf(`"plan":%q`, plan))
		}
	}
	g.comeBack(user, country, d, date, created)
}

// comeBack adds the weeks after someone signed up.
func (g *generator) comeBack(user, country string, d device, signedUp time.Time, created bool) {
	devices := []device{d}
	second := g.percent(22) // logs in on another device at the first later visit
	improved := signedUp.Sub(g.start) >= improvedWeek*7*day
	for week := 1; ; week++ {
		monday := postgres.WeekOf(signedUp).AddDate(0, 0, 7*week)
		if monday.After(g.now) {
			return
		}
		chance := returning[min(week, len(returning))-1]
		if improved {
			chance = chance * 5 / 4
		}
		if !created {
			chance /= 3
		}
		if !g.percent(chance) {
			continue
		}
		for range 1 + g.rng.IntN(3) {
			at := g.timeOn(monday.Add(g.days(0, 4)))
			if g.percent(12) {
				at = g.timeOn(monday.Add(g.days(5, 6)))
			}
			if second {
				second = false
				other := g.device(country, !d.mobile)
				g.add("page_viewed", other.id, other, at, `"path":"/login"`)
				at = at.Add(g.between(minute/3, minute))
				g.login(user, other, at)
				devices = append(devices, other)
			}
			used := devices[g.rng.IntN(len(devices))]
			at = g.browse(user, used, at.Add(time.Second), appPages, 1+g.rng.IntN(5), "")
			if created {
				for range g.rng.IntN(4) {
					g.add("task_completed", user, used, at, "")
					at = at.Add(g.between(minute, 9*minute))
				}
				if g.percent(6) {
					g.add("invite_sent", user, used, at, "")
				}
			}
		}
	}
}

// browse adds some page views and returns a time after the last one. The first one also gets
// the property first, if there is one.
func (g *generator) browse(who string, d device, at time.Time, pages []choice, views int, first string) time.Time {
	for range views {
		properties := fmt.Sprintf(`"path":%q`, g.pick(pages))
		if first != "" {
			properties, first = properties+","+first, ""
		}
		g.add("page_viewed", who, d, at, properties)
		at = at.Add(g.between(8*time.Second, 4*minute))
	}
	return at
}

func (g *generator) login(user string, d device, at time.Time) {
	g.add(people.Identify, user, d, at, fmt.Sprintf(`"$anon_distinct_id":%q`, d.id))
}

func (g *generator) add(name, who string, d device, at time.Time, properties string) {
	e := &postgres.Event{Name: name, DistinctID: who, Timestamp: at, ReceivedAt: at}
	// Always use the same number of random values, so that now does not change earlier events.
	binary.BigEndian.PutUint64(e.UUID[:8], uint64(at.UnixMilli())<<16|0x7000|g.rng.Uint64N(1<<12)) // version 7
	binary.BigEndian.PutUint64(e.UUID[8:], 1<<63|g.rng.Uint64N(1<<62))
	if at.After(g.now) {
		return
	}
	if properties != "" {
		properties = "," + properties
	}
	e.Properties = []byte("{" + d.properties + properties + "}")
	g.events = append(g.events, e)
}

func (g *generator) percent(n int) bool { return g.rng.IntN(100) < n }

// days returns a whole number of days, both ends included.
func (g *generator) days(from, to int) time.Duration {
	return time.Duration(from+g.rng.IntN(to-from+1)) * day
}

func (g *generator) between(from, to time.Duration) time.Duration {
	return from + time.Duration(g.rng.Int64N(int64((to-from)/time.Millisecond)))*time.Millisecond
}

func (g *generator) timeOn(date time.Time) time.Time {
	return date.Add(time.Duration(g.index(len(hours), func(i int) int { return hours[i] })) * time.Hour).Add(g.between(0, time.Hour))
}

func (g *generator) pick(choices []choice) string {
	return choices[g.index(len(choices), func(i int) int { return choices[i].weight })].value
}

// index picks one of n by weight.
func (g *generator) index(n int, weight func(int) int) int {
	total := 0
	for i := range n {
		total += weight(i)
	}
	left := g.rng.IntN(total)
	for i := range n {
		if left -= weight(i); left < 0 {
			return i
		}
	}
	panic("unreachable: the weights add up to the total")
}
