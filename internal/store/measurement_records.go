package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

type MeasurementQuery struct {
	Date, Tool, Node, Status, Timezone, Anchor string
	Page, Limit                                int
}

// The date rail and the page must see the same grants and same snapshot.
// Materialize only keys; retrieve complete measurements for the page alone.
func (s *Store) MeasurementRecords(ctx context.Context, q MeasurementQuery) (core.MeasurementPage, error) {
	page := core.MeasurementPage{Page: q.Page, Limit: q.Limit, Dates: []core.MeasurementDay{}, Records: []core.MeasurementRecord{}}
	settings, err := s.PanelSettings(ctx)
	if err != nil {
		return page, err
	}
	zone := settings.TimeZone
	if zone == "browser" {
		zone = q.Timezone
	}
	if zone == "" {
		zone = "UTC"
	}
	page.Timezone = zone
	day := q.Date
	if day == "" || day == "all" {
		day = time.Now().UTC().Format(time.DateOnly)
		q.Date = ""
	}
	if _, _, err := core.IPQualityDateRange(day, zone); err != nil {
		return page, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	tool, protocol, _ := strings.Cut(q.Tool, "-")
	args := []any{zone, q.Date, tool, protocol, q.Node, q.Status, q.Limit, q.Page, q.Anchor}
	access := diagnosticSessionAccessClause(ctx, &args)
	rows, err := s.pool.Query(ctx, `WITH visible AS (
        SELECT ds.id,ds.created_at,to_char(ds.created_at AT TIME ZONE $1,'YYYY-MM-DD') AS day,
        ds.measurement_status AS status
        FROM network_diagnostic_sessions ds WHERE ds.state IN ('succeeded','failed','canceled')
        AND dependent_task_id IS NULL AND NOT `+diagnosticIsTopologyProbe+` AND `+access+`
        AND ($3='' OR ds.document#>>'{request,parameters,tool}'=$3)
        AND ($4='' OR ds.document#>>'{request,parameters,protocol}'=$4)
        AND ($5='' OR $5=ds.node1 OR $5=ds.node2 OR $5=ANY(ds.node_ids))
    ), matches AS MATERIALIZED (SELECT * FROM visible WHERE $6='' OR status=$6),
    days AS (SELECT day,count(*) AS n FROM matches GROUP BY day),
    filtered AS NOT MATERIALIZED (SELECT * FROM matches WHERE $2='' OR day=$2),
    -- Locate the anchor only in this authorized, filtered snapshot. An absent
    -- or inaccessible ID falls back to the requested page without a lookup
    -- outside matches. Ordinary pagination skips the rank calculation.
    target AS MATERIALIZED (
        SELECT CASE WHEN $9='' THEN $8::bigint ELSE COALESCE((
            SELECT 1 + (SELECT count(*) FROM filtered newer
                WHERE (newer.created_at,newer.id) > (anchor.created_at,anchor.id)) / $7::bigint
            FROM filtered anchor WHERE anchor.id=$9),$8::bigint) END AS page
    ), selected AS (
        SELECT * FROM filtered ORDER BY created_at DESC,id DESC LIMIT $7 OFFSET (SELECT (page-1)*$7 FROM target)
    )
    SELECT days.day,days.n,selected.status,ds.document,target.page FROM days CROSS JOIN target LEFT JOIN selected USING(day)
        LEFT JOIN network_diagnostic_sessions ds ON ds.id=selected.id ORDER BY days.day DESC,selected.created_at DESC,selected.id DESC`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var group core.MeasurementDay
		var status *string
		var raw []byte
		if err := rows.Scan(&group.Date, &group.Count, &status, &raw, &page.Page); err != nil {
			return page, err
		}
		if len(page.Dates) == 0 || page.Dates[len(page.Dates)-1].Date != group.Date {
			page.Dates = append(page.Dates, group)
			if q.Date == "" || q.Date == group.Date {
				page.Total += group.Count
			}
		}
		if status == nil {
			continue
		}
		var d core.DiagnosticSession
		if err := json.Unmarshal(raw, &d); err != nil {
			return page, err
		}
		page.Records = append(page.Records, measurementRecord(d, group.Date, *status))
	}
	return page, rows.Err()
}

func measurementRecord(d core.DiagnosticSession, day, status string) core.MeasurementRecord {
	req := d.Request
	p := req.Parameters
	record := core.MeasurementRecord{ID: d.ID, CreatedAt: d.CreatedAt, Date: day, Tool: p.Tool, Protocol: p.Protocol,
		Node1: req.Node1, Node2: req.Node2, Regions: d.Regions, Bidirectional: req.Bidirectional, Reverse: p.Reverse, Family: "IPv4", Status: status}
	if strings.Contains(req.Node1.Address, ":") {
		record.Family = "IPv6"
	}
	if len(req.Nodes) > 2 {
		// Segment latencies are not an end-to-end measurement.
		record.Nodes = req.Nodes
		return record
	}
	if status == "unreached" && (p.Tool == "ping" || p.Tool == "mtr") {
		return record
	}
	key := "-forward"
	if p.Tool == "iperf3" {
		key = "-client"
	}
	type sample struct {
		Rate    *float64 `json:"bits_per_second"`
		Seconds float64  `json:"seconds"`
		Bytes   float64  `json:"bytes"`
	}
	var output struct {
		Average    *float64                `json:"avg_ms"`
		Received   *int                    `json:"received"`
		Reached    *bool                   `json:"reached"`
		PathEnd    struct{ Reason string } `json:"path_end"`
		StopReason struct{ Reason string }
		Hops       [][]struct{ TTL int }
		Stats      []struct {
			Average  *float64 `json:"avg_ms"`
			Received int      `json:"received"`
		}
		Intervals []struct {
			Sum sample `json:"sum"`
		} `json:"intervals"`
		End struct {
			Received sample `json:"sum_received"`
			Sent     sample `json:"sum_sent"`
			Sum      sample `json:"sum"`
		} `json:"end"`
	}
	if json.Unmarshal(d.Results[d.ID+key].Output, &output) != nil {
		return record
	}
	switch p.Tool {
	case "ping":
		if (output.Received == nil || *output.Received > 0) && (output.Reached == nil || *output.Reached) {
			record.Value, record.Unit = output.Average, "ms"
		}
	case "traceroute":
		var hops float64
		for _, row := range output.Hops {
			for _, h := range row {
				hops = max(hops, float64(h.TTL))
			}
		}
		if hops > 0 {
			record.Value, record.Unit = &hops, "跳"
		}
	case "mtr":
		reached := output.PathEnd.Reason == "destination_reached" || output.StopReason.Reason == "destination_reached" || output.Reached != nil && *output.Reached
		if n := len(output.Stats); reached && n > 0 && output.Stats[n-1].Received > 0 {
			record.Value, record.Unit = output.Stats[n-1].Average, "ms"
		}
	case "iperf3":
		var seconds, bytes float64
		for _, interval := range output.Intervals {
			seconds += interval.Sum.Seconds
			bytes += interval.Sum.Bytes
		}
		for _, s := range []sample{output.End.Received, output.End.Sum, output.End.Sent} {
			if s.Rate != nil {
				value := *s.Rate / 1e6
				record.Value, record.Unit = &value, "Mbit/s"
				return record
			}
		}
		if seconds > 0 {
			value := bytes * 8 / seconds / 1e6
			record.Value, record.Unit = &value, "Mbit/s"
		}
	}
	return record
}
