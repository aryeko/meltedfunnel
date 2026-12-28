package demo

import (
	"fmt"

	"github.com/aryeko/meltedfunnel/internal/postgres"
)

// Board returns the finished board of the demo project.
func Board() postgres.Board {
	trend := func(event, rest string) string {
		return fmt.Sprintf(`{"kind":"TrendsQuery","series":[{"kind":"EventsNode","event":%q,"math":"total"}]%s}`, event, rest)
	}
	return postgres.Board{
		Name:    "Weekly review",
		Filters: []byte(`{"date_from":"-12w","properties":[]}`),
		Charts: []postgres.Chart{
			{Name: "Who stays", Query: []byte(`{"kind":"RetentionQuery","retentionFilter":{"period":"Week","totalIntervals":53,
				"retentionType":"retention_first_ever_occurrence","targetEntity":{"id":"signed_up","type":"events"},
				"returningEntity":{"id":null,"type":"events"}}}`)},
			{Name: "From first visit to order", Query: []byte(`{"kind":"FunnelsQuery","series":[
				{"kind":"EventsNode","event":"page_viewed"},{"kind":"EventsNode","event":"signed_up"},
				{"kind":"EventsNode","event":"project_created"},{"kind":"EventsNode","event":"order_completed"}],
				"funnelsFilter":{"funnelWindowInterval":7,"funnelWindowIntervalUnit":"day"}}`)},
			{Name: "Signups", Query: []byte(trend("signed_up", ""))},
			{Name: "Countries", Query: []byte(trend("signed_up", `,"trendsFilter":{"display":"ActionsBarValue"},
				"breakdownFilter":{"breakdown":"country","breakdown_type":"event","breakdown_limit":6,
				"breakdown_hide_other_aggregation":true}`))},
		},
	}
}
