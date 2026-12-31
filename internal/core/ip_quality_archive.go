package core

import (
	"encoding/json"
	"net/netip"
	"time"
)

const MaxIPQualityArchiveBytes = 2 << 20

func IPQualityReportAddress(report json.RawMessage) netip.Addr {
	var value struct{ Head struct{ IP string } }
	_ = json.Unmarshal(report, &value)
	address, _ := netip.ParseAddr(value.Head.IP)
	return address.Unmap()
}

func IPQualityReportFamily(report json.RawMessage) int {
	if IPQualityReportAddress(report).Is4() {
		return 4
	}
	return 6
}

// The panel renders this image from the stored JSON; it is never fetched from
// an upstream report host.
type IPQualityArchiveInfo struct {
	Index      int       `json:"index,omitempty"`
	Family     int       `json:"family"`
	SHA256     string    `json:"sha256"`
	Size       int       `json:"size"`
	RenderedAt time.Time `json:"rendered_at"`
}

// Content stays out of JSON/WSS/history. Only the panel serves these bytes.
type IPQualityArchive struct {
	IPQualityArchiveInfo
	Content    []byte `json:"-"`
	SourceText string `json:"-"`
}
