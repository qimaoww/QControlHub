package api

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// Consume field labels such as "IP:" and "source:" before matching addresses.
// Otherwise the separator (and any trailing hex letters) can be mistaken for
// part of the IPv6 literal. A label must contain a non-hex word character.
const ipQualityFieldLabel = `[\w\p{Han}-]*[g-z_\p{Han}][\w\p{Han}-]*:`
const ipQualityIPv4Token = `(?:[0-9]{1,3}\.){3}[0-9]{1,3}`

var ipQualityAddressToken = regexp.MustCompile(`(?i)` + ipQualityFieldLabel + `|(?:[0-9a-f]{0,4}:){2,}(?:` + ipQualityIPv4Token + `|[0-9a-f]{0,4})|` + ipQualityIPv4Token)

func maskIPQualityLines(lines []ipQualityLine) error {
	var subject netip.Addr
	var header ipQualityLine
	columns := 0
	for _, line := range lines {
		columns = max(columns, ipQualityLineWidth(line))
		if value, ok := ipQualityReportTitleAddress(line.visibleText()); ok {
			address, err := netip.ParseAddr(value)
			if err != nil || address.Zone() != "" || subject.IsValid() {
				return errors.New("报告标题地址无效")
			}
			subject = address.Unmap()
			header = line
		}
	}
	if !subject.IsValid() {
		return errors.New("报告缺少地址标题")
	}

	masked := maskedIPQualityAddress(subject)
	for _, line := range lines {
		text := line.visibleText()
		var matches [][]int
		for _, span := range ipQualityAddressToken.FindAllStringIndex(text, -1) {
			address, err := netip.ParseAddr(text[span[0]:span[1]])
			if err == nil && address.Unmap() == subject {
				matches = append(matches, span)
			}
		}
		// A colour change can split an address across cells. Insert the
		// replacement once, retaining the styles of all surrounding text.
		offset := 0
		for i := range line {
			if len(matches) == 0 {
				break
			}
			end := offset + len(line[i].text)
			var part strings.Builder
			start := offset
			for len(matches) > 0 && matches[0][0] < end {
				span := matches[0]
				if span[0] >= start {
					part.WriteString(text[start:span[0]])
					part.WriteString(masked)
				}
				start = min(span[1], end)
				if span[1] > end {
					break
				}
				matches = matches[1:]
			}
			part.WriteString(text[start:end])
			line[i].text = part.String()
			offset = end
		}
	}
	if value, ok := ipQualityReportTitleAddress(header.visibleText()); !ok || value != masked {
		return errors.New("无法隐藏报告标题地址")
	}
	// Keep the native centered title aligned with the report banner.
	if padding := len(header[0].text) - len(strings.TrimLeft(header[0].text, " ")); padding > 0 {
		contentWidth := ipQualityLineWidth(header) - padding
		header[0].text = strings.Repeat(" ", max(0, (columns-contentWidth)/2)) + header[0].text[padding:]
	}
	return nil
}

func ipQualityReportTitleAddress(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if rest, english := strings.CutPrefix(text, "IP QUALITY CHECK REPORT"); english {
		value, ok := strings.CutPrefix(strings.TrimPrefix(rest, "(LITE)"), ":")
		return strings.TrimSpace(value), ok
	}
	text, ok := strings.CutPrefix(text, "IP质量体检报告")
	if !ok {
		return "", false
	}
	// The detector emits this alternate title when it prints a Lite report.
	text = strings.TrimPrefix(text, "(Lite)")
	text, ok = strings.CutPrefix(text, "：")
	return strings.TrimSpace(text), ok
}

func (line ipQualityLine) visibleText() string {
	var text strings.Builder
	for _, cell := range line {
		text.WriteString(cell.text)
	}
	return text.String()
}

func maskedIPQualityAddress(address netip.Addr) string {
	if address.Is4() {
		octets := strings.Split(address.String(), ".")
		return strings.Join(octets[:2], ".") + ".*.*"
	}
	// Show the /48 prefix explicitly, even when a zero group was compressed.
	raw := address.As16()
	return fmt.Sprintf("%x:%x:%x:*:*:*:*:*", binary.BigEndian.Uint16(raw[0:2]),
		binary.BigEndian.Uint16(raw[2:4]), binary.BigEndian.Uint16(raw[4:6]))
}
