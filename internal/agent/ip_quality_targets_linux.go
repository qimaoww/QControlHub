//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

// Use a single coherent probe snapshot. Interface addresses can supply a bind
// for a verified exit (including NAT), but never create a detection target.
func (p *PublicIPProber) ipQualityTargets(family int) []core.PublicIPBinding {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if !p.enabled {
		p.mu.Unlock()
		return nil
	}
	metrics := core.HostMetrics{PublicIPv4: p.addresses[0], PublicIPv6: p.addresses[1], PublicIPv4Source: p.sources[0], PublicIPv6Source: p.sources[1], NetworkInterfaces: p.interfaces, PublicIPBindings: p.bindings}
	p.mu.Unlock()
	var targets []core.PublicIPBinding
	for _, ip := range netpolicy.ResolveNodeIPs(metrics, map[string]string{core.NodeIPModeLabel: core.NodeIPModeProbe}) {
		addr := netip.MustParseAddr(ip.Address)
		if family != 0 && (family == 4) != addr.Is4() {
			continue
		}
		target := core.PublicIPBinding{Address: ip.Address}
		for _, binding := range metrics.PublicIPBindings {
			if binding.Address == ip.Address && core.HasInterfaceAddress(metrics.NetworkInterfaces, binding.LocalAddress) {
				target.LocalAddress = binding.LocalAddress
				break
			}
		}
		if target.LocalAddress == "" && core.HasInterfaceAddress(metrics.NetworkInterfaces, ip.Address) {
			target.LocalAddress = ip.Address
		}
		// A default route behind NAT may have no explicit bind. The returned
		// report still has to match the observed public address exactly.
		targets = append(targets, target)
	}
	return targets
}

func ipQualityFlags(options core.IPQualityOptions, target core.PublicIPBinding) []string {
	var flags []string
	family := options.Family
	if target.Address != "" {
		family = 6
		if netip.MustParseAddr(target.Address).Is4() {
			family = 4
		}
	}
	if family != 0 {
		flags = append(flags, "-"+strconv.Itoa(family))
	}
	if options.Language == "en" {
		flags = append(flags, "-l", "en")
	}
	if target.LocalAddress != "" {
		flags = append(flags, "-i", target.LocalAddress)
	}
	return flags
}

// The detector starts its own pool of network workers. Run it serially and
// share the task lease across exits so one stalled route cannot starve the rest.
func executeIPQualityTargets(ctx context.Context, bash, program, directory string, options core.IPQualityOptions, targets []core.PublicIPBinding, progress func(string)) (core.IPQualityResult, error) {
	result := core.IPQualityResult{Options: options.NonDefault()}
	timeout := core.IPQualityTimeout
	if options.TimeoutSeconds > 0 {
		timeout = time.Duration(options.TimeoutSeconds) * time.Second
	}
	remaining := core.MaxIPQualityBatchBytes - 8192 // envelope and per-address failures
	var lastErr error
	for i, target := range targets {
		if err := ctx.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return core.IPQualityResult{}, err
		}
		budget := timeout
		if end, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(end)/time.Duration(len(targets)-i))
		}
		attempt, cancel := context.WithTimeout(ctx, budget)
		report, err := executeIPQualityTarget(attempt, bash, program, directory, options, target, progress)
		timedOut := errors.Is(attempt.Err(), context.DeadlineExceeded)
		cancel()
		if !options.AllIPs {
			report.Options = result.Options
			return report, err
		}
		reason := ""
		switch {
		case err != nil:
			lastErr = err
			reason = "failed"
			if timedOut {
				reason = "timeout"
			}
		case len(report.Reports) != 1 || core.IPQualityReportAddress(report.Reports[0]).String() != target.Address:
			lastErr = errors.New("检测报告与已验证的公网出口不一致")
			reason = "mismatch"
		default:
			encoded, _ := json.Marshal(report)
			if len(encoded) > remaining {
				reason = "size"
			} else {
				remaining -= len(encoded)
				result.Reports = append(result.Reports, report.Reports[0])
				result.ReportsText = append(result.ReportsText, report.ReportsText[0])
			}
		}
		if reason != "" {
			result.Failures = append(result.Failures, core.IPQualityFailure{IP: target.Address, Reason: reason})
		}
	}
	if len(result.Reports) == 0 {
		return core.IPQualityResult{}, fmt.Errorf("%d 个出口均未生成有效报告：%w", len(targets), lastErr)
	}
	return result, nil
}

func executeIPQualityTarget(ctx context.Context, bash, program, directory string, options core.IPQualityOptions, target core.PublicIPBinding, progress func(string)) (core.IPQualityResult, error) {
	if err := ctx.Err(); err != nil {
		return core.IPQualityResult{}, err
	}
	// The upstream script refuses to overwrite an existing output file. Keep
	// its scratch files separate while using the same verified download.
	work, err := os.MkdirTemp(directory, "check-")
	if err != nil {
		return core.IPQualityResult{}, err
	}
	defer os.RemoveAll(work)
	if err := os.Link(filepath.Join(directory, "detector.sh"), filepath.Join(work, "detector.sh")); err != nil {
		return core.IPQualityResult{}, err
	}
	return executeIPQualityInDirectory(ctx, bash, program, work, progress, ipQualityFlags(options, target)...)
}
