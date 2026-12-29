package core

import (
	"strings"
	"testing"
)

func TestDashboardProbePairRequestNormalizeAndValidate(t *testing.T) {
	t.Parallel()
	valid := DashboardProbePairRequest{
		Name:          "  HK -> SG Latency  ",
		GroupName:     "  默认分组  ",
		Node1:         DiagnosticEndpoint{AgentID: "agt_0123456789abcdef", Address: "198.51.100.10"},
		Node2:         DiagnosticEndpoint{AgentID: "agt_fedcba9876543210", Address: "203.0.113.20"},
		Bidirectional: true,
	}
	req := valid
	if err := req.NormalizeAndValidate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.Name != "HK -> SG Latency" || req.Parameters.Tool != "ping" || req.Parameters.Protocol != "icmp" || req.Parameters.Count != DashboardProbeDefaultCount || req.AutoIntervalSeconds != 60 {
		t.Fatalf("unexpected normalized defaults: %+v", req)
	}

	custom := DashboardProbePairRequest{
		GroupName:  "公网拨测",
		TargetMode: "ip",
		Node1:      DiagnosticEndpoint{AgentID: "agt_0123456789abcdef", Address: "198.51.100.10"},
		Node2:      DiagnosticEndpoint{Address: "1.1.1.1"},
		Parameters: DiagnosticParameters{Count: 4, IntervalMS: 250, TimeoutMS: 1200, Size: 64},
	}
	if err := custom.NormalizeAndValidate(); err != nil {
		t.Fatalf("custom IP probe rejected: %v", err)
	}

	autoTrue := true
	autoFalse := false
	cases := []struct {
		name   string
		mutate func(*DashboardProbePairRequest)
	}{
		{"explicit custom empty group", func(r *DashboardProbePairRequest) { r.GroupName = ""; r.GroupNameAuto = &autoFalse }},
		{"explicit custom blank group", func(r *DashboardProbePairRequest) { r.GroupName = "   "; r.GroupNameAuto = &autoFalse }},
		{"auto with custom group", func(r *DashboardProbePairRequest) { r.GroupName = "手动名"; r.GroupNameAuto = &autoTrue }},
		{"control group", func(r *DashboardProbePairRequest) { r.GroupName = "a\nb" }},
		{"long group", func(r *DashboardProbePairRequest) { r.GroupName = strings.Repeat("组", 41) }},
		{"long name", func(r *DashboardProbePairRequest) { r.Name = strings.Repeat("a", 81) }},
		{"mixed family", func(r *DashboardProbePairRequest) { r.Node2.Address = "2001:db8::2" }},
		{"same agent", func(r *DashboardProbePairRequest) { r.Node2.AgentID = r.Node1.AgentID }},
		{"loopback target", func(r *DashboardProbePairRequest) {
			r.TargetMode = "ip"
			r.Bidirectional = false
			r.Node2 = DiagnosticEndpoint{Address: "127.0.0.1"}
		}},
		{"custom bidirectional", func(r *DashboardProbePairRequest) {
			r.TargetMode = "ip"
			r.Bidirectional = true
			r.Node2 = DiagnosticEndpoint{Address: "1.1.1.1"}
		}},
		{"custom bound node", func(r *DashboardProbePairRequest) {
			r.TargetMode = "ip"
			r.Bidirectional = false
			r.Node2.AgentID = "agt_fedcba9876543210"
		}},
		{"custom same ip", func(r *DashboardProbePairRequest) {
			r.TargetMode = "ip"
			r.Bidirectional = false
			r.Node2 = DiagnosticEndpoint{Address: r.Node1.Address}
		}},
		{"wrong tool", func(r *DashboardProbePairRequest) { r.Parameters.Tool = "mtr" }},
		{"too small interval", func(r *DashboardProbePairRequest) { r.AutoIntervalSeconds = 10 }},
		{"too large interval", func(r *DashboardProbePairRequest) { r.AutoIntervalSeconds = 3601 }},
		{"invalid count", func(r *DashboardProbePairRequest) { r.Parameters.Count = 101 }},
		{"negative size", func(r *DashboardProbePairRequest) { r.Parameters.Size = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := valid
			tc.mutate(&bad)
			if err := bad.NormalizeAndValidate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}

	chain := DashboardProbePairRequest{
		Name:      "  A-B-C-D Full Chain  ",
		GroupName: "  亚太骨干组  ",
		Nodes: []DiagnosticEndpoint{
			{AgentID: "agt_a", Address: "198.51.100.1"},
			{AgentID: "agt_b", Address: "198.51.100.2"},
			{AgentID: "agt_c", Address: "198.51.100.3"},
			{AgentID: "agt_d", Address: "198.51.100.4"},
		},
		Bidirectional: true,
	}
	if err := chain.NormalizeAndValidate(); err != nil {
		t.Fatalf("valid A-B-C-D chain rejected: %v", err)
	}
	if chain.GroupName != "亚太骨干组" || chain.Node1.AgentID != "agt_a" || chain.Node2.AgentID != "agt_d" || len(chain.Nodes) != 4 {
		t.Fatalf("unexpected normalized chain: %+v", chain)
	}

	dupChain := chain
	dupChain.Nodes = []DiagnosticEndpoint{
		{AgentID: "agt_a", Address: "198.51.100.1"},
		{AgentID: "agt_b", Address: "198.51.100.2"},
		{AgentID: "agt_a", Address: "198.51.100.1"},
	}
	if err := dupChain.NormalizeAndValidate(); err == nil {
		t.Fatal("duplicate agent in chain must be rejected")
	}

	mixedChain := chain
	mixedChain.Nodes = []DiagnosticEndpoint{
		{AgentID: "agt_a", Address: "198.51.100.1"},
		{AgentID: "agt_b", Address: "2001:db8::2"},
		{AgentID: "agt_c", Address: "198.51.100.3"},
	}
	if err := mixedChain.NormalizeAndValidate(); err == nil {
		t.Fatal("mixed IPv4/IPv6 hop chain must be rejected")
	}

	customChain := DashboardProbePairRequest{
		GroupName:  "多跳IP非法组",
		TargetMode: "ip",
		Nodes: []DiagnosticEndpoint{
			{AgentID: "agt_a", Address: "198.51.100.1"},
			{AgentID: "agt_b", Address: "198.51.100.2"},
			{Address: "1.1.1.1"},
		},
	}
	if err := customChain.NormalizeAndValidate(); err == nil {
		t.Fatal("custom IP mode with >2 hops must be rejected")
	}

	omittedGroup := valid
	omittedGroup.GroupName = ""
	omittedGroup.GroupNameAuto = nil
	if err := omittedGroup.NormalizeAndValidate(); err != nil {
		t.Fatalf("omitted group_name must default to auto-follow: %v", err)
	}
	if !omittedGroup.WantsAutoGroupName() {
		t.Fatal("omitted group_name did not enable WantsAutoGroupName")
	}
	explicitAuto := valid
	explicitAuto.GroupName = "   "
	explicitAuto.GroupNameAuto = &autoTrue
	if err := explicitAuto.NormalizeAndValidate(); err != nil {
		t.Fatalf("group_name_auto=true with blank group_name rejected: %v", err)
	}
	if !explicitAuto.WantsAutoGroupName() || explicitAuto.GroupName != "" {
		t.Fatalf("unexpected explicit auto result: %+v", explicitAuto)
	}
}

func TestFormatDefaultDashboardProbeGroupNameAndDeduplicate(t *testing.T) {
	t.Parallel()
	if got := ShortProbeNodeName("东京 · JP-03"); got != "JP-03" {
		t.Fatalf("ShortProbeNodeName(东京 · JP-03) = %q, want JP-03", got)
	}
	if got := ShortProbeNodeName("DataWave HK"); got != "DataWave HK" {
		t.Fatalf("ShortProbeNodeName(DataWave HK) = %q, want DataWave HK", got)
	}
	if got := FormatDefaultDashboardProbeGroupName([]string{"DataWave HK", "Datawave SG"}, "", true); got != "DataWave HK ⇄ Datawave SG" {
		t.Fatalf("2-node bidir = %q", got)
	}
	if got := FormatDefaultDashboardProbeGroupName([]string{"DataWave HK", "Datawave SG"}, "", false); got != "DataWave HK → Datawave SG" {
		t.Fatalf("2-node unidir = %q", got)
	}
	if got := FormatDefaultDashboardProbeGroupName([]string{"东京 · JP-03", "香港 · HK-01", "新加坡 · SG-02"}, "", true); got != "JP-03 ⇄ HK-01 ⇄ SG-02" {
		t.Fatalf("3-node bidir = %q", got)
	}
	if got := FormatDefaultDashboardProbeGroupName([]string{"新加坡 · SG-02", "1.1.1.1"}, "ip", false); got != "SG-02 → 1.1.1.1" {
		t.Fatalf("custom IP = %q", got)
	}
	// Long multi-hop chain (>40 runes) compresses middle hops to ellipsis.
	longChain := FormatDefaultDashboardProbeGroupName(
		[]string{"新加坡 · SG-02", "香港 · HK-01", "东京 · JP-03", "悉尼 · AU-05", "洛杉矶 · US-07", "温哥华 · CA-11"},
		"", true,
	)
	if longChain != "SG-02 ⇄ … ⇄ CA-11" {
		t.Fatalf("long multi-hop = %q, want SG-02 ⇄ … ⇄ CA-11", longChain)
	}
	// Long 2-node names stay within 40 runes while preserving both endpoints.
	longPair := FormatDefaultDashboardProbeGroupName(
		[]string{"VeryLongProvider Hong Kong Premium 01", "VeryLongProvider Singapore Premium 02"},
		"", true,
	)
	if len([]rune(longPair)) > DashboardProbeGroupNameMax || !strings.Contains(longPair, " ⇄ ") {
		t.Fatalf("long 2-node = %q (runes=%d)", longPair, len([]rune(longPair)))
	}
	// Deduplication appends (2), (3) while honoring 40-rune limit.
	used := map[string]bool{
		"DataWave HK ⇄ Datawave SG":     true,
		"DataWave HK ⇄ Datawave SG (2)": true,
	}
	if got := DeduplicateDashboardProbeGroupName("DataWave HK ⇄ Datawave SG", used); got != "DataWave HK ⇄ Datawave SG (3)" {
		t.Fatalf("dedup = %q", got)
	}
	exact40 := strings.Repeat("节点", 20)
	if got := DeduplicateDashboardProbeGroupName(exact40, map[string]bool{exact40: true}); len([]rune(got)) > DashboardProbeGroupNameMax || !strings.HasSuffix(got, " (2)") {
		t.Fatalf("40-rune dedup = %q (runes=%d)", got, len([]rune(got)))
	}
}
