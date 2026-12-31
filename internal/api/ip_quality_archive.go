package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// renderIPQualityArchives draws each stored report into the SVG the panel
// serves. Nothing is fetched from upstream, so a valid report always archives
// and detection no longer depends on an upload endpoint.
func renderIPQualityArchives(result *core.IPQualityResult) ([]core.IPQualityArchive, error) {
	archives := make([]core.IPQualityArchive, 0, len(result.Reports))
	next := map[int]int{}
	for index, report := range result.Reports {
		if index >= len(result.ReportsText) || strings.TrimSpace(result.ReportsText[index]) == "" {
			return nil, errors.New("Agent 未返回报告原文，请升级 Agent 后重新检测")
		}
		family := core.IPQualityReportFamily(report)
		if result.Options != nil && result.Options.AllIPs {
			var printed netip.Addr
			for _, line := range ipQualityStyledLines(result.ReportsText[index]) {
				if ip, ok := ipQualityReportTitleAddress(line.visibleText()); ok {
					if printed.IsValid() {
						return nil, errors.New("报告标题重复")
					}
					printed, _ = netip.ParseAddr(ip)
				}
			}
			if printed.Unmap() != core.IPQualityReportAddress(report) {
				return nil, errors.New("报告图片地址与出口不匹配")
			}
		}
		content, err := renderIPQualitySVG(result.ReportsText[index], false)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(content)
		archives = append(archives, core.IPQualityArchive{
			IPQualityArchiveInfo: core.IPQualityArchiveInfo{
				Family: family, Index: next[family],
				SHA256:     hex.EncodeToString(digest[:]),
				Size:       len(content),
				RenderedAt: time.Now().UTC(),
			},
			Content: content,
		})
		next[family]++
	}
	return archives, nil
}

func (s *Server) completeAgentTask(ctx context.Context, agentID, taskID string, result *core.TaskResultRequest) error {
	var archives []core.IPQualityArchive
	if result.Success && result.IPQuality != nil {
		allowed, err := s.store.CanArchiveIPQualityResult(ctx, agentID, taskID, result.LeaseID)
		if err != nil {
			return err
		}
		if allowed {
			report, err := core.NormalizeIPQualityResult(result.IPQuality)
			if err == nil {
				archives, err = renderIPQualityArchives(&report)
			}
			if err != nil {
				result.Success, result.Output, result.Error = false, "", "IPQuality 报告未生成存档图："+err.Error()
				archives = nil
			}
		}
	}
	return s.store.CompleteTask(ctx, agentID, taskID, *result, archives...)
}

func (s *Server) getIPQualityArchive(w http.ResponseWriter, request *http.Request) {
	family, err := strconv.Atoi(request.PathValue("family"))
	if err != nil || (family != 4 && family != 6) {
		writeError(w, http.StatusBadRequest, "family must be 4 or 6")
		return
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "报告查询参数编码无效")
		return
	}
	index := 0
	if values, present := query["index"]; present {
		index, err = strconv.Atoi(values[0])
		if len(values) != 1 || err != nil || index < 0 || index >= core.MaxIPQualityFamilyReports {
			writeError(w, http.StatusBadRequest, "报告序号无效")
			return
		}
	}
	maskIP := false
	if values, present := query["mask_ip"]; present {
		if len(values) != 1 || (values[0] != "true" && values[0] != "false") {
			writeError(w, http.StatusBadRequest, "mask_ip 必须是单个 true 或 false 值")
			return
		}
		maskIP = values[0] == "true"
	}
	archive, err := s.store.GetIPQualityArchiveAt(request.Context(), request.PathValue("id"), family, index)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// Masked responses must never fall back to the stored original.
	if maskIP || (query.Get("layout") == "aligned" && archive.SourceText != "") {
		content, err := renderIPQualitySVG(archive.SourceText, maskIP)
		if err == nil {
			archive.Content = content
		} else if maskIP {
			writeError(w, http.StatusConflict, "无法生成脱敏报告，请重新检测")
			return
		}
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	disposition := "inline"
	if query.Get("download") == "1" {
		disposition = "attachment"
	}
	suffix := ""
	if index > 0 {
		suffix = "-" + strconv.Itoa(index+1)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="ip-quality-ipv%d%s.svg"`, disposition, family, suffix))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(archive.Content)))
	_, _ = w.Write(archive.Content)
}
