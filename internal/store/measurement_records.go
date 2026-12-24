package store

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

type MeasurementQuery struct {
	Date, Tool, Node, Status, Timezone, Anchor, Before, After string
	Page, Limit                                               int
}

// The order key comes from PostgreSQL, not the legacy JSON timestamp or a
// browser Date (which would round away microseconds). It is a position only:
// the boundary row need not exist and every read reapplies the current grants.
func measurementCursor(created time.Time, id string) string {
	key := binary.BigEndian.AppendUint64(nil, uint64(created.UnixMicro()))
	return base64.RawURLEncoding.EncodeToString(append(key, id...))
}

func measurementBoundary(q MeasurementQuery) (time.Time, string, error) {
	if q.Before == "" && q.After == "" {
		return time.Time{}, "", nil
	}
	if q.Anchor != "" || (q.Before != "" && q.After != "") || len(q.Before)+len(q.After) > 144 {
		return time.Time{}, "", ErrInvalid
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(q.Before + q.After)
	if err != nil || len(key) <= 8 || len(key) > 108 {
		return time.Time{}, "", ErrInvalid
	}
	created := time.UnixMicro(int64(binary.BigEndian.Uint64(key))).UTC()
	id := string(key[8:])
	if created.Year() < 1 || created.Year() > 9999 || !utf8.ValidString(id) || strings.ContainsRune(id, 0) || measurementCursor(created, id) != q.Before+q.After {
		return time.Time{}, "", ErrInvalid
	}
	return created, id, nil
}

// The recent picker and archive use the same projection. Keep only values
// consumed by recentMetric, measurementUnreached and measurementRecord. In
// particular, route addresses, per-hop samples, logs and raw tool output never
// travel from PostgreSQL for a historical list. Unknown legacy output is empty.
const diagnosticPickerDocument = `(document - 'results' - 'bind_addresses') ||
    jsonb_build_object('summary_only',true,'results',COALESCE((
        SELECT jsonb_object_agg(key,jsonb_strip_nulls(jsonb_build_object(
            'id',COALESCE(value->>'id',key),'state',value->'state','cleaned',value->'cleaned',
            'error',CASE WHEN value->>'error'<>'' THEN 'error' END,
            'output',CASE WHEN jsonb_typeof(outp)='object' THEN jsonb_build_object(
                'received',outp->'received','reached',outp->'reached','avg_ms',outp->'avg_ms',
                'path_end',CASE WHEN jsonb_typeof(outp->'path_end')='object' THEN jsonb_build_object('reason',outp#>'{path_end,reason}') END,
                'StopReason',CASE WHEN jsonb_typeof(outp->'StopReason')='object' THEN jsonb_build_object('reason',outp#>'{StopReason,reason}') END,
                'stats',CASE WHEN last_stat IS NOT NULL THEN jsonb_build_array(jsonb_build_object(
                    'received',last_stat->'received','avg_ms',last_stat->'avg_ms')) END,
                'Hops',CASE WHEN outp ? 'Hops' THEN (SELECT jsonb_build_array(jsonb_build_array(jsonb_build_object('TTL',
                    max((ttl#>>'{}')::numeric)))) FROM jsonb_path_query(outp,'$.Hops[*][*].TTL ? (@.type() == "number")') ttl) END,
                'end',CASE WHEN outp ? 'end' THEN jsonb_build_object(
                    'sum_received',jsonb_build_object('bits_per_second',outp#>'{end,sum_received,bits_per_second}'),
                    'sum',jsonb_build_object('bits_per_second',outp#>'{end,sum,bits_per_second}'),
                    'sum_sent',jsonb_build_object('bits_per_second',outp#>'{end,sum_sent,bits_per_second}')) END,
                'intervals',CASE WHEN outp ? 'intervals' AND NOT (
                    COALESCE(jsonb_typeof(outp#>'{end,sum_received,bits_per_second}')='number',false) OR
                    COALESCE(jsonb_typeof(outp#>'{end,sum,bits_per_second}')='number',false) OR
                    COALESCE(jsonb_typeof(outp#>'{end,sum_sent,bits_per_second}')='number',false))
                    THEN (SELECT jsonb_agg(jsonb_build_object('sum',jsonb_build_object('seconds',sample->'seconds','bytes',sample->'bytes')))
                        FROM jsonb_path_query(outp,'$.intervals[*].sum') sample) END
            ) END)))
        FROM jsonb_each(CASE WHEN jsonb_typeof(document->'results')='object' THEN document->'results' ELSE '{}' END) r
        CROSS JOIN LATERAL (SELECT value->'output' AS outp) o
        CROSS JOIN LATERAL (SELECT jsonb_path_query_array(outp,'$.stats[*] ? (@.type() == "object")')-> -1 AS last_stat) stat
    ),'{}'::jsonb))`

func (s *Store) MeasurementRecords(ctx context.Context, q MeasurementQuery) (core.MeasurementPage, error) {
	var page core.MeasurementPage
	err := s.withReadOnlyNoJIT(ctx, "", func(reader requestExecutor) error {
		var err error
		page, err = s.readMeasurementRecords(ctx, reader, q)
		return err
	})
	return page, err
}

// The date rail and the page must see the same grants and same snapshot.
// Materialize only keys; project picker metrics for the page alone.
func (s *Store) readMeasurementRecords(ctx context.Context, reader requestExecutor, q MeasurementQuery) (core.MeasurementPage, error) {
	page := core.MeasurementPage{Page: q.Page, Limit: q.Limit, Dates: []core.MeasurementDay{}, Records: []core.MeasurementRecord{}}
	boundary, id, err := measurementBoundary(q)
	if err != nil {
		return page, err
	}
	settings, err := s.panelSettingsForOwner(ctx, reader, scopeForConfig(ctx).OwnerID)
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
	selection := `ORDER BY created_at DESC,id DESC LIMIT $7 OFFSET (SELECT (page-1)*$7 FROM target)`
	if id != "" {
		args = append(args, boundary, id)
		selection = `WHERE (created_at,id)<($10::timestamptz,$11::text) ORDER BY created_at DESC,id DESC LIMIT $7`
		if q.After != "" {
			selection = `WHERE (created_at,id)>($10::timestamptz,$11::text) ORDER BY created_at,id LIMIT $7`
		}
	}
	access := diagnosticSessionAccessClause(ctx, &args)
	rows, err := reader.Query(ctx, `WITH visible AS (
        SELECT ds.id,ds.created_at,to_char(ds.created_at AT TIME ZONE $1,'YYYY-MM-DD') AS day,
        ds.measurement_status AS status
        FROM network_diagnostic_sessions ds WHERE ds.state IN ('succeeded','failed','canceled')
        AND ds.document ? 'id' AND dependent_task_id IS NULL AND NOT `+diagnosticIsTopologyProbe+` AND `+access+`
        AND ($3='' OR ds.document#>>'{request,parameters,tool}'=$3)
        AND ($4='' OR ds.document#>>'{request,parameters,protocol}'=$4)
        AND ($5='' OR $5=ds.node1 OR $5=ds.node2 OR $5=ANY(ds.node_ids))
    ), matches AS MATERIALIZED (SELECT * FROM visible WHERE $6='' OR status=$6),
    days AS (SELECT day,count(*) AS n,to_hex(bit_xor(hashtextextended(id,0))) AS membership FROM matches GROUP BY day),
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
        SELECT * FROM filtered `+selection+`
    )
    SELECT days.day,days.n,days.membership,selected.status,
        CASE WHEN selected.id IS NOT NULL THEN `+diagnosticPickerDocument+` END,
        target.page,selected.created_at,selected.id
    FROM days CROSS JOIN target LEFT JOIN selected USING(day)
        LEFT JOIN network_diagnostic_sessions ds ON ds.id=selected.id ORDER BY days.day DESC,selected.created_at DESC,selected.id DESC`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var group core.MeasurementDay
		var status, recordID *string
		var created *time.Time
		var raw []byte
		if err := rows.Scan(&group.Date, &group.Count, &group.Membership, &status, &raw, &page.Page, &created, &recordID); err != nil {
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
		page.EndCursor = measurementCursor(*created, *recordID)
		if page.StartCursor == "" {
			page.StartCursor = page.EndCursor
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
