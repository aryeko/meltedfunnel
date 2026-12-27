// Package bench creates benchmark data, loads it and checks the server's answers.
package bench

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"
	"uuid"
)

const (
	projectCount = 20
	days         = 90
	// eventsPerUser sets how many users a dataset has: 1% of its events.
	eventsPerUser = 100
	// One event in missingCountry has no country.
	missingCountry = 50
)

// The dates are fixed, so a dataset does not depend on when it is made. The range
// starts on a Tuesday and ends with a full week, Monday to Sunday.
var firstDay = time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)

var (
	eventNames = []string{"page_viewed", "button_clicked", "item_viewed", "search_performed",
		"item_added", "signed_in", "checkout_started", "order_completed", "signed_up",
		"file_exported", "invite_sent", "plan_upgraded"}
	countries = []string{"US", "IN", "GB", "DE", "BR", "FR", "CA", "JP", "AU", "ES", "IT", "NL",
		"MX", "PL", "SE", "KR", "TR", "ID", "IL", "CH", "AR", "BE", "SG", "DK", "NO", "FI",
		"IE", "PT", "ZA", "NZ"}
	browsers  = []string{"Chrome", "Safari", "Edge", "Firefox", "Opera"}
	systems   = []string{"Windows", "iOS", "macOS", "Android", "Linux"}
	paths     = []string{"/", "/pricing", "/docs", "/search", "/settings", "/checkout", "/blog", "/about"}
	referrers = []string{"https://www.google.com/", "https://github.com/", "https://news.ycombinator.com/", ""}
	widths    = []string{"1920", "1440", "390", "1536", "2560"}
)

// Event is one generated event. Project, Name, Country and Browser are indexes. Country is
// len(countries) when the event has none.
type Event struct {
	Project, Name, Country, Browser, User int
	UUID                                  uuid.UUID
	Timestamp, ReceivedAt                 time.Time
	Properties                            []byte // valid until the next event
}

// DistinctID is unique only inside a project, as in real data.
func (e *Event) DistinctID() string { return distinctID(e.User) }

func distinctID(user int) string { return "user_" + strconv.Itoa(user+1) }

// Generator makes the same events in the same order for the same seed and count.
// Events are in time order, as they would arrive. It uses only whole numbers,
// because rounding of fractions can differ between processors.
type Generator struct {
	rng      *rand.Rand
	count    int
	next     int
	projects skew
	users    []skew // one per project
	names    skew
	country  skew
	small    skew // for lists of up to 8 values
	digest   hash.Hash
	event    Event
}

// NewGenerator prepares a dataset of count events.
func NewGenerator(seed uint64, count int) *Generator {
	g := &Generator{
		rng:      rand.New(rand.NewPCG(seed, 0)),
		count:    count,
		projects: newSkew(projectCount, 1),
		names:    newSkew(len(eventNames), 1),
		country:  newSkew(len(countries), 1),
		small:    newSkew(8, 1),
		digest:   sha256.New(),
	}
	for p := range projectCount {
		events := uint64(count) * g.projects.weight(p) / g.projects.total()
		// The busiest user is about 10 times as active as the one ranked 100th.
		g.users = append(g.users, newSkew(int(max(events/eventsPerUser, 10)), 10))
	}
	return g
}

// Next returns the next event, or nil after the last. The event is reused.
func (g *Generator) Next() *Event {
	if g.next == g.count {
		return nil
	}
	e := &g.event
	// Each event gets an equal slice of the range and a random time inside it.
	const span = uint64(days * 24 * time.Hour / time.Microsecond)
	slice := span / uint64(g.count)
	offset := uint64(g.next)*slice + g.rng.Uint64N(slice)
	e.Timestamp = firstDay.Add(time.Duration(offset) * time.Microsecond)
	e.ReceivedAt = e.Timestamp.Add(time.Duration(g.rng.Uint64N(2_000_000)) * time.Microsecond)
	e.Project = g.projects.pick(g.rng)
	e.User = g.users[e.Project].pick(g.rng)
	e.Name = g.names.pick(g.rng)
	e.Country = g.country.pick(g.rng)
	if g.rng.Uint64N(missingCountry) == 0 {
		e.Country = len(countries)
	}
	e.UUID = g.uuid(e.Timestamp)
	e.Browser = g.oneOf(browsers)
	e.Properties = g.properties(e.Properties[:0], e.Country, e.Browser)
	g.next++
	g.addToDigest(e)
	return e
}

// uuid returns a version 7 UUID, which starts with its time in milliseconds.
func (g *Generator) uuid(at time.Time) (id uuid.UUID) {
	binary.BigEndian.PutUint64(id[:8], uint64(at.UnixMilli())<<16|0x7000|g.rng.Uint64N(1<<12))
	binary.BigEndian.PutUint64(id[8:], 1<<63|g.rng.Uint64N(1<<62))
	return id
}

func (g *Generator) properties(b []byte, country, browser int) []byte {
	b = append(b, '{')
	if country < len(countries) {
		b = append(b, `"country":"`+countries[country]+`",`...)
	}
	b = append(b, `"browser":"`+browsers[browser]+`","os":"`+systems[g.oneOf(systems)]+`","path":"`+paths[g.oneOf(paths)]+
		`","referrer":"`+referrers[g.oneOf(referrers)]+`","screen_width":`+widths[g.oneOf(widths)]+`,"app_version":"2.`...)
	b = strconv.AppendUint(b, g.rng.Uint64N(20), 10)
	b = append(b, `.0","session_id":"`...)
	b = hex.AppendEncode(b, binary.BigEndian.AppendUint64(nil, g.rng.Uint64()))
	return append(b, `"}`...)
}

// oneOf returns the index of one of the values.
func (g *Generator) oneOf(values []string) int {
	return g.small.pick(g.rng) % len(values)
}

func (g *Generator) addToDigest(e *Event) {
	b := binary.BigEndian.AppendUint64(nil, uint64(e.Project))
	b = binary.BigEndian.AppendUint64(b, uint64(e.User))
	b = binary.BigEndian.AppendUint64(b, uint64(e.Timestamp.UnixMicro()))
	b = binary.BigEndian.AppendUint64(b, uint64(e.ReceivedAt.UnixMicro()))
	b = append(b, e.UUID[:]...)
	b = append(b, eventNames[e.Name]...)
	g.digest.Write(append(b, e.Properties...))
}

// Digest identifies the events returned so far. Equal digests mean equal data.
func (g *Generator) Digest() string { return hex.EncodeToString(g.digest.Sum(nil)) }

// skew picks indexes so that low ones are far more likely: the weight of index i
// is 1/(i+flatness). It holds running totals of the weights.
type skew []uint64

func newSkew(n, flatness int) skew {
	s := make(skew, n)
	var sum uint64
	for i := range s {
		sum += 1_000_000_000 / uint64(i+flatness)
		s[i] = sum
	}
	return s
}

func (s skew) total() uint64 { return s[len(s)-1] }

func (s skew) weight(i int) uint64 {
	if i == 0 {
		return s[0]
	}
	return s[i] - s[i-1]
}

func (s skew) pick(rng *rand.Rand) int {
	i, _ := slices.BinarySearch(s, rng.Uint64N(s.total())+1)
	return i
}
