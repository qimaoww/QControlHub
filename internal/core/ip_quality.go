package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"
	"unicode/utf8"
)

const (
	AgentFeatureIPQuality        = "ip-quality-v2"
	AgentFeatureIPQualityOptions = "ip-quality-options-v1"
	MaxIPQualityFamilyReports    = MaxPublicIPBindingsPerFamily + 1
	// Reserve space for the task envelope and diagnostics within the WSS frame.
	MaxIPQualityBatchBytes  = MaxCoreLogWireBytes * 3 / 4
	MaxIPQualityResultBytes = 128 << 10
	IPQualityTimeout        = 10 * time.Minute
	// Leave time for WSS result delivery before a disconnected execution is retried.
	IPQualityLeaseTimeout = IPQualityTimeout + 2*time.Minute
)

// IPQualityOptions is a typed allowlist, never a shell command. The Agent
// resolves the current egress addresses at execution time, including retries.
type IPQualityOptions struct {
	AllIPs         bool   `json:"all_ips,omitempty"`
	Family         int    `json:"family,omitempty"`
	Language       string `json:"language,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

func (o IPQualityOptions) Validate() error {
	if o.Family != 0 && o.Family != 4 && o.Family != 6 {
		return errors.New("地址族须为 0、4 或 6")
	}
	if o.Language != "" && o.Language != "cn" && o.Language != "en" {
		return errors.New("报告语言须为 cn 或 en")
	}
	if o.TimeoutSeconds != 0 && (o.TimeoutSeconds < 30 || o.TimeoutSeconds > int(IPQualityTimeout/time.Second)) {
		return errors.New("单次检测超时须为 30 至 600 秒")
	}
	return nil
}

func (o IPQualityOptions) NonDefault() *IPQualityOptions {
	if o.Language == "cn" {
		o.Language = ""
	}
	if o.TimeoutSeconds == int(IPQualityTimeout/time.Second) {
		o.TimeoutSeconds = 0
	}
	if o == (IPQualityOptions{}) {
		return nil
	}
	return &o
}

type IPQualityFailure struct {
	IP     string `json:"ip"`
	Reason string `json:"reason"`
}

// IPQuality retains the upstream database-specific values. The databases do
// not share a scoring scale; missing results must not become zero-risk scores.
// The panel renders its own report image from these bytes.
type IPQualityResult struct {
	Options  *IPQualityOptions  `json:"options,omitempty"`
	Failures []IPQualityFailure `json:"failures,omitempty"`
	Reports  []json.RawMessage  `json:"reports"`
	// ReportsText carries the detector's own printed report, one entry per
	// address, including its ANSI colour codes. The panel renders the
	// archived image from this text, so the image is exactly what the terminal
	// shows instead of a re-derived approximation.
	ReportsText []string `json:"reports_text,omitempty"`
}

type IPQualityRecord struct {
	TaskID     string                 `json:"task_id"`
	AgentID    string                 `json:"agent_id"`
	Status     TaskStatus             `json:"status"`
	Error      string                 `json:"error,omitempty"`
	CreatedAt  time.Time              `json:"created_at"`
	StartedAt  *time.Time             `json:"started_at,omitempty"`
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Result     *IPQualityResult       `json:"result,omitempty"`
	Archives   []IPQualityArchiveInfo `json:"archives,omitempty"`
	// Retain the previous report while a newer check is unfinished or failed.
	// Date views restrict this fallback to the same local submission date.
	// Its timestamps and task ID belong to that successful check.
	LastSuccessful *IPQualityRecord `json:"last_successful,omitempty"`
}

type IPQualitySchedule struct {
	Options   *IPQualityOptions `json:"options,omitempty"`
	AgentID   string            `json:"agent_id"`
	Enabled   bool              `json:"enabled"`
	NextRunAt time.Time         `json:"next_run_at"`
}

type IPQualityHistory struct {
	Date      string              `json:"date"`
	Timezone  string              `json:"timezone"`
	Dates     []string            `json:"dates"`
	Records   []IPQualityRecord   `json:"records"`
	Schedules []IPQualitySchedule `json:"schedules"`
}

// ParseIPQualityReports consumes the JSON object stream produced by ip.sh -o:
// dual-stack output contains two adjacent objects, not a JSON array.
func ParseIPQualityReports(content []byte) (IPQualityResult, error) {
	if len(content) > MaxIPQualityResultBytes || !utf8.Valid(content) {
		return IPQualityResult{}, errors.New("IPQuality report is too large or is not UTF-8")
	}
	result := IPQualityResult{}
	decoder := json.NewDecoder(bytes.NewReader(content))
	for {
		var report json.RawMessage
		err := decoder.Decode(&report)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return IPQualityResult{}, fmt.Errorf("invalid IPQuality JSON: %w", err)
		}
		result.Reports = append(result.Reports, report)
		if len(result.Reports) > 2 {
			return IPQualityResult{}, errors.New("IPQuality returned more than two address families")
		}
	}
	return NormalizeIPQualityResult(&result)
}

// NormalizeIPQualityResult is also used at the authenticated result boundary;
// neither a process exit status nor an Agent's success flag proves a report.
func NormalizeIPQualityResult(input *IPQualityResult) (IPQualityResult, error) {
	if input == nil || len(input.Reports) == 0 {
		return IPQualityResult{}, errors.New("IPQuality must return at least one report")
	}
	var options IPQualityOptions
	if input.Options != nil {
		options = *input.Options
	}
	if err := options.Validate(); err != nil {
		return IPQualityResult{}, err
	}
	limit, perFamily := MaxIPQualityResultBytes, 1
	if options.AllIPs {
		limit, perFamily = MaxIPQualityBatchBytes, MaxIPQualityFamilyReports
	}
	if len(input.Reports)+len(input.Failures) > 2*perFamily || (!options.AllIPs && len(input.Failures) > 0) {
		return IPQualityResult{}, errors.New("invalid IPQuality batch size")
	}
	result := IPQualityResult{Options: options.NonDefault(), Reports: make([]json.RawMessage, 0, len(input.Reports))}
	seen := map[netip.Addr]bool{}
	families := map[int]int{}
	checkAddress := func(ip string) error {
		address, err := netip.ParseAddr(ip)
		address = address.Unmap()
		if err != nil || !address.IsGlobalUnicast() || address.IsPrivate() || address.Zone() != "" {
			return errors.New("IPQuality report must identify a full public IP address")
		}
		family := 6
		if address.Is4() {
			family = 4
		}
		families[family]++
		if seen[address] || families[family] > perFamily || (options.Family != 0 && options.Family != family) {
			return errors.New("IPQuality returned a duplicate or unexpected address")
		}
		seen[address] = true
		return nil
	}
	for _, failure := range input.Failures {
		if err := checkAddress(failure.IP); err != nil {
			return IPQualityResult{}, err
		}
		switch failure.Reason {
		case "timeout", "mismatch", "failed", "size":
		default:
			return IPQualityResult{}, errors.New("unknown IPQuality failure reason")
		}
		result.Failures = append(result.Failures, failure)
	}
	total := 0
	for _, raw := range input.Reports {
		total += len(raw)
		if total > limit || !utf8.Valid(raw) {
			return IPQualityResult{}, errors.New("IPQuality report is too large or is not UTF-8")
		}
		var report map[string]json.RawMessage
		if err := json.Unmarshal(raw, &report); err != nil || report == nil {
			return IPQualityResult{}, errors.New("IPQuality report must be an object")
		}
		var head struct {
			IP string `json:"IP"`
		}
		if err := json.Unmarshal(report["Head"], &head); err != nil {
			return IPQualityResult{}, errors.New("IPQuality report is missing its header")
		}
		if err := checkAddress(head.IP); err != nil {
			return IPQualityResult{}, err
		}
		for _, section := range []string{"Info", "Type", "Score", "Factor", "Media", "Mail"} {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(report[section], &fields); err != nil || fields == nil {
				return IPQualityResult{}, fmt.Errorf("IPQuality report has an invalid %s section", section)
			}
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return IPQualityResult{}, err
		}
		result.Reports = append(result.Reports, json.RawMessage(compact.Bytes()))
	}
	if len(input.ReportsText) != 0 {
		if len(input.ReportsText) != len(result.Reports) {
			return IPQualityResult{}, errors.New("IPQuality printed report does not match address families")
		}
		total := 0
		for _, text := range input.ReportsText {
			total += len(text)
			if text == "" || total > limit || !utf8.ValidString(text) {
				return IPQualityResult{}, errors.New("IPQuality printed report is too large or is not UTF-8")
			}
		}
		result.ReportsText = input.ReportsText
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > limit {
		return IPQualityResult{}, errors.New("encoded IPQuality result exceeds the size limit")
	}
	return result, nil
}
