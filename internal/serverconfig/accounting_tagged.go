package serverconfig

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func prepareTaggedAccounting(engine core.Engine, root map[string]any, plan *AccountingPlan, forceMarks bool) error {
	inbounds, _ := root["inbounds"].([]any)
	if engine == core.EngineSingBox {
		var err error
		inbounds, err = singBoxAccountingEntries(root)
		if err != nil {
			return err
		}
		endpoints, _ := root["endpoints"].([]any)
		// Endpoint byte counters are not exposed by the core statistics API.
		// Route every listener through real, marked per-port outbound copies.
		forceMarks = forceMarks || len(endpoints) > 0
	}
	outbounds, _ := root["outbounds"].([]any)
	if len(outbounds) == 0 {
		return fmt.Errorf("no configured outbounds")
	}
	xray := engine == core.EngineXray
	if xray {
		address, err := xrayAccountingAPIAddress(root)
		if err != nil {
			return err
		}
		plan.API = address
	}
	apiTag := "qch-stat-api"
	if xray && stringValue(mapValue(root["api"])["tag"]) != "" {
		apiTag = stringValue(mapValue(root["api"])["tag"])
	}
	routeKey, targetKey, inKey, kindKey, portKey := "route", "outbound", "inbound", "type", "listen_port"
	if xray {
		routeKey, targetKey, inKey, kindKey, portKey = "routing", "outboundTag", "inboundTag", "protocol", "port"
	}
	route := mapValue(root[routeKey])
	if route == nil {
		route = map[string]any{}
	}
	if !xray && route["balancers"] != nil || xray && root["endpoints"] != nil {
		return fmt.Errorf("balancer/endpoint routing requires explicit accounting mapping")
	}
	if root["reverse"] != nil {
		return fmt.Errorf("reverse routing requires explicit independent exit mapping")
	}
	// Loopback is reachable through direct proxy outbounds. Deny these
	// destination ports before any user route, including domain-based routes,
	// so DNS aliases and IP encodings cannot expose the reset-capable API.
	guard := map[string]any{"port": []int{10085, 10086}, "action": "reject"}
	if xray {
		guard = map[string]any{"type": "field", "port": "10085,10086", "outboundTag": "qch-stat-block"}
		if api := mapValue(root["api"]); stringValue(api["listen"]) != "" {
			_, port, _ := net.SplitHostPort(plan.API)
			if port != "10085" && port != "10086" {
				guard["port"] = fmt.Sprintf("%s,%s", guard["port"], port)
			}
		}
		for _, raw := range inbounds {
			in := mapValue(raw)
			if xrayInternalAPIInbound(root, in) {
				listen := stringValue(in["listen"])
				if listen != "127.0.0.1" && listen != "::1" {
					return fmt.Errorf("existing Xray API inbound must listen on loopback before enabling statistics")
				}
				port := trafficPortNumber(in["port"])
				if port != 0 && port != 10085 && port != 10086 {
					guard["port"] = fmt.Sprintf("%s,%d", guard["port"], port)
				}
			}
		}
		found := false
		for _, raw := range outbounds {
			out := mapValue(raw)
			if stringValue(out["tag"]) == "qch-stat-block" {
				if !accountingGeneratedSubset([]any{out}, []any{map[string]any{"tag": "qch-stat-block", "protocol": "blackhole"}}) {
					return fmt.Errorf("reserved statistics protection outbound conflicts with custom configuration")
				}
				found = true
			}
		}
		if !found {
			outbounds = append(outbounds, map[string]any{"tag": "qch-stat-block", "protocol": "blackhole"})
		}
	}
	var originals []any
	var priorClones []any
	byTag := map[string]map[string]any{}
	// Untagged outbounds are legal defaults. Give them stable, collision-free
	// identities without changing their order or any existing route targets.
	usedTags := map[string]bool{apiTag: true}
	usedTags[stringValue(route["final"])] = true
	routeRules, _ := route["rules"].([]any)
	for _, raw := range routeRules {
		usedTags[stringValue(mapValue(raw)[targetKey])] = true
	}
	for _, raw := range outbounds {
		if out := mapValue(raw); out != nil {
			usedTags[stringValue(out["tag"])] = true
		}
	}
	for index, raw := range outbounds {
		out := mapValue(raw)
		if out == nil {
			return fmt.Errorf("outbounds[%d] must be an object", index)
		}
		tag := stringValue(out["tag"])
		if tag == "" {
			if value, exists := out["tag"]; exists && value != "" {
				return fmt.Errorf("outbounds[%d].tag must be a string", index)
			}
			for suffix := index + 1; ; suffix++ {
				tag = fmt.Sprintf("qch-outbound-%d", suffix)
				if !usedTags[tag] {
					break
				}
			}
			out["tag"] = tag
			usedTags[tag] = true
		}
		if strings.HasPrefix(tag, accountingPrefix) {
			priorClones = append(priorClones, raw)
			continue
		}
		if byTag[tag] != nil {
			return fmt.Errorf("outbounds[%d].tag duplicates an earlier outbound; assign distinct tags and update the intended route targets", index)
		}
		if out["detour"] != nil || out["proxySettings"] != nil || !accountingMultiplexDisabled(out["mux"]) || !accountingMultiplexDisabled(out["multiplex"]) || out[kindKey] == "selector" || out[kindKey] == "urltest" || mapValue(mapValue(out["streamSettings"])["sockopt"])["dialerProxy"] != nil {
			return fmt.Errorf("chained, balanced or multiplexed outbound %s requires explicit accounting mapping", tag)
		}
		byTag[tag] = out
		originals = append(originals, raw)
	}
	if len(originals) == 0 {
		return fmt.Errorf("no original outbounds; only generated accounting copies remain")
	}
	if len(originals) > 64 {
		return fmt.Errorf("original outbound count exceeds 64")
	}
	if xray && (!tagPattern.MatchString(apiTag) || byTag[apiTag] != nil || strings.HasPrefix(apiTag, accountingPrefix)) {
		return fmt.Errorf("Xray API tag conflicts with proxy outbound tags")
	}
	balancers, ok := route["balancers"].([]any)
	if route["balancers"] != nil && !ok {
		return fmt.Errorf("Xray routing.balancers must be a list")
	}
	var originalBalancers, priorBalancers []any
	balancersByTag := map[string]map[string]any{}
	for _, raw := range balancers {
		balancer := mapValue(raw)
		tag := stringValue(balancer["tag"])
		if strings.HasPrefix(tag, accountingPrefix) {
			priorBalancers = append(priorBalancers, raw)
			continue
		}
		if !xray || !managedFallbackTagPattern.MatchString(tag) {
			return fmt.Errorf("balancer/endpoint routing requires explicit accounting mapping")
		}
		selectors := stringSliceValue(balancer["selector"])
		fallback := stringValue(balancer["fallbackTag"])
		validExit := func(tag string) bool {
			out := byTag[tag]
			return out != nil && out["protocol"] != "blackhole" && out["protocol"] != "dns"
		}
		if len(balancer) != 3 || len(selectors) != 1 || selectors[0] == fallback || !validExit(selectors[0]) || !validExit(fallback) || root[xrayObservatoryKey(root)] == nil {
			return fmt.Errorf("Xray fallback balancer requires one valid primary, one fallback and an observatory")
		}
		if balancersByTag[tag] != nil {
			return fmt.Errorf("Xray fallback balancer tags must be unique")
		}
		balancersByTag[tag] = balancer
		originalBalancers = append(originalBalancers, raw)
	}
	defaultTag := stringValue(mapValue(originals[0])["tag"])
	if !xray && stringValue(route["final"]) != "" {
		defaultTag = stringValue(route["final"])
	}
	if byTag[defaultTag] == nil {
		return fmt.Errorf("unknown default outbound")
	}
	// Xray protocol writers can bypass the core's outbound byte wrapper (the
	// native VLESS regression reproduces an uplink of zero). Use socket marks
	// for the whole configuration when protocol exits are present, never mix
	// listener bytes with an incomplete API counter or estimate missing bytes.
	// An explicit inbound-to-outbound binding always uses per-port marks,
	// including direct exits and sing-box builds with a native statistics API.
	// Generated fallback rules are not user bindings and must not change the
	// accounting source merely because an existing plan is compiled again.
	marked := forceMarks
	// Retain a previously verified marked plan when importing a shared runtime.
	// The exact generated clones are checked below; edited marks still fail.
	for _, raw := range priorClones {
		clone := mapValue(raw)
		if xray && mapValue(mapValue(clone["streamSettings"])["sockopt"])["mark"] != nil || !xray && clone["routing_mark"] != nil {
			marked = true
		}
	}
	for _, raw := range routeRules {
		rule := mapValue(raw)
		if xray && stringValue(rule["balancerTag"]) != "" && accountingBoundInbound(rule, true) != "" {
			marked = true
			continue
		}
		target := byTag[stringValue(rule[targetKey])]
		if target == nil || target[kindKey] == "block" || target[kindKey] == "blackhole" || target[kindKey] == "dns" {
			continue
		}
		if tag := accountingBoundInbound(rule, xray); tag != "" {
			for _, rawIn := range inbounds {
				in := mapValue(rawIn)
				if in["tag"] == tag && trafficPortNumber(in[portKey]) != 0 && !(xray && xrayInternalAPIInbound(root, in)) {
					marked = true
				}
			}
		}
	}
	if xray {
		for _, raw := range originals {
			switch stringValue(mapValue(raw)[kindKey]) {
			case "freedom", "blackhole", "dns":
			case "vless", "vmess", "trojan", "shadowsocks", "socks", "http":
				marked = true
			default:
				return fmt.Errorf("outbound protocol requires explicit accounting mapping")
			}
		}
		if marked {
			for _, raw := range originals {
				mark := mapValue(mapValue(mapValue(raw)["streamSettings"])["sockopt"])["mark"]
				if mark != nil && mark != json.Number("0") {
					return fmt.Errorf("custom outbound socket mark requires manual review")
				}
			}
		}
	} else if marked {
		for _, raw := range originals {
			if mapValue(raw)["routing_mark"] != nil {
				return fmt.Errorf("custom routing_mark requires manual review")
			}
		}
	}
	if marked {
		plan.Source = "nft-dual"
	}
	var originalRules []any
	var priorRules []any
	rules, _ := route["rules"].([]any)
	for _, raw := range rules {
		if accountingGeneratedSubset([]any{raw}, []any{guard}) {
			continue
		}
		rule := mapValue(raw)
		if rule == nil {
			return fmt.Errorf("invalid routing rule")
		}
		if strings.HasPrefix(stringValue(rule[targetKey]), accountingPrefix) || strings.HasPrefix(stringValue(rule["balancerTag"]), accountingPrefix) {
			priorRules = append(priorRules, raw)
			continue
		}
		if rule["balancerTag"] != nil && (!xray || balancersByTag[stringValue(rule["balancerTag"])] == nil) || rule["rules"] != nil || rule["invert"] == true {
			return fmt.Errorf("logical/balancer rules require explicit accounting mapping")
		}
		if !xray {
			switch stringValue(rule["action"]) {
			case "", "route":
				if stringValue(rule[targetKey]) == "" {
					return fmt.Errorf("routing rules require an explicit outbound")
				}
			case "reject", "hijack-dns", "sniff", "resolve", "route-options":
				if rule[targetKey] != nil {
					return fmt.Errorf("non-routing actions cannot select an outbound")
				}
			default:
				return fmt.Errorf("routing action requires explicit independent exit mapping")
			}
		}
		originalRules = append(originalRules, raw)
	}
	var clones, legacyClones, generatedBalancers []any
	var generatedSize accountingOutputSize
	seenPorts, seenTags := map[int]bool{}, map[string]bool{}
	for index, raw := range inbounds {
		in := mapValue(raw)
		tag := stringValue(in["tag"])
		port := trafficPortNumber(in[portKey])
		if xray && (xrayInternalAPIInbound(root, in) || xhttpGroupOwner(root, tag) != "") {
			continue
		}
		if !tagPattern.MatchString(tag) || seenTags[tag] {
			return fmt.Errorf("inbounds[%d].tag %q 必须是合法且唯一的标识", index, tag)
		}
		if port == 0 || seenPorts[port] {
			return fmt.Errorf("inbounds[%d].%s 必须是可独立统计的唯一端口", index, portKey)
		}
		if settings := mapValue(in["settings"]); settings["fallbacks"] != nil && len(xhttpGroupRouteTags(root, tag)) == 1 {
			return fmt.Errorf("inbound fallbacks require explicit independent exit mapping")
		}
		for _, key := range []string{"allocate", "detour", "listen_ports"} {
			if in[key] != nil {
				return fmt.Errorf("dynamic or redirected listeners require explicit independent exit mapping")
			}
		}
		seenPorts[port], seenTags[tag] = true, true
		entry := AccountingPort{Port: port, Inbound: tag}
		if xray {
			if tags := xhttpGroupRouteTags(root, tag); len(tags) > 1 {
				entry.Aliases = tags[1:]
				var err error
				entry.User, err = xhttpAccountingUser(root, in)
				if err != nil {
					return err
				}
			}
		}
		if marked {
			entry.Mark = uint32(0x51430000) | uint32(port)
		}
		for _, rawOut := range originals {
			out := mapValue(rawOut)
			original := stringValue(out["tag"])
			if out[kindKey] == "block" || out[kindKey] == "blackhole" || out[kindKey] == "dns" {
				continue
			}
			clone := maps.Clone(out)
			clone["tag"] = accountingTag(port, original)
			if marked {
				legacyClones = append(legacyClones, maps.Clone(clone))
			}
			if marked && xray {
				stream := maps.Clone(mapValue(clone["streamSettings"]))
				if stream == nil {
					stream = map[string]any{}
				}
				sockopt := maps.Clone(mapValue(stream["sockopt"]))
				if sockopt == nil {
					sockopt = map[string]any{}
				}
				sockopt["mark"] = entry.Mark
				stream["sockopt"], clone["streamSettings"] = sockopt, stream
			} else if marked {
				clone["routing_mark"] = entry.Mark
			}
			if err := generatedSize.addJSON(clone); err != nil {
				return err
			}
			clones = append(clones, clone)
			entry.Outbounds = append(entry.Outbounds, stringValue(clone["tag"]))
		}
		plan.Ports = append(plan.Ports, entry)
	}
	compiled := []any{guard}
	var apiRules []any
	for _, raw := range originalRules {
		rule := mapValue(raw)
		target := stringValue(rule[targetKey])
		balancerTag := stringValue(rule["balancerTag"])
		if xray && balancerTag != "" {
			for _, entry := range plan.Ports {
				if !accountingEntryMatches(rule[inKey], entry) {
					continue
				}
				balancer := balancersByTag[balancerTag]
				selectors := stringSliceValue(balancer["selector"])
				cloneBalancer := map[string]any{
					"tag":         accountingTag(entry.Port, balancerTag),
					"selector":    []string{accountingTag(entry.Port, selectors[0])},
					"fallbackTag": accountingTag(entry.Port, stringValue(balancer["fallbackTag"])),
				}
				if err := generatedSize.addJSON(cloneBalancer); err != nil {
					return err
				}
				generatedBalancers = append(generatedBalancers, cloneBalancer)
				if err := observeXrayFallbackPrimary(root, accountingTag(entry.Port, selectors[0])); err != nil {
					return err
				}
				cloneRule := maps.Clone(rule)
				cloneRule[inKey] = accountingEntryRuleTags(rule[inKey], entry)
				cloneRule["balancerTag"] = accountingTag(entry.Port, balancerTag)
				if err := generatedSize.addJSON(cloneRule); err != nil {
					return err
				}
				compiled = append(compiled, cloneRule)
			}
			compiled = append(compiled, raw)
			continue
		}
		if target != "" && byTag[target] == nil && !(xray && target == apiTag) {
			return fmt.Errorf("unknown route target %s", target)
		}
		if xray && target == apiTag {
			// Only dedicated loopback API routes may precede the API port guard.
			tags, ok := rule[inKey].([]any)
			if !ok || len(tags) == 0 {
				return fmt.Errorf("Xray API route requires explicit internal inbounds")
			}
			for _, tag := range tags {
				valid := false
				for _, rawIn := range inbounds {
					in := mapValue(rawIn)
					if in["tag"] == tag && xrayInternalAPIInbound(root, in) {
						valid = true
					}
				}
				if !valid {
					return fmt.Errorf("Xray API route includes a non-internal inbound")
				}
			}
			apiRules = append(apiRules, raw)
			continue
		}
		for _, entry := range plan.Ports {
			if !accountingEntryMatches(rule[inKey], entry) {
				continue
			}
			out := byTag[target]
			if out == nil || out[kindKey] == "block" || out[kindKey] == "blackhole" || out[kindKey] == "dns" {
				continue
			}
			clone := maps.Clone(rule)
			clone[inKey] = accountingEntryRuleTags(rule[inKey], entry)
			clone[targetKey] = accountingTag(entry.Port, target)
			if err := generatedSize.addJSON(clone); err != nil {
				return err
			}
			compiled = append(compiled, clone)
		}
		compiled = append(compiled, raw)
	}
	for _, entry := range plan.Ports {
		out := byTag[defaultTag]
		if out[kindKey] == "block" || out[kindKey] == "blackhole" || out[kindKey] == "dns" {
			continue
		}
		rule := map[string]any{inKey: append([]string{entry.Inbound}, entry.Aliases...), targetKey: accountingTag(entry.Port, defaultTag)}
		if xray {
			rule["type"] = "field"
		} else {
			rule["action"] = "route"
		}
		if err := generatedSize.addJSON(rule); err != nil {
			return err
		}
		compiled = append(compiled, rule)
	}
	compiled = append(apiRules, compiled...)
	route["rules"] = compiled
	if len(originalBalancers) > 0 {
		route["balancers"] = append(originalBalancers, generatedBalancers...)
	}
	if !accountingGeneratedSubset(priorClones, append(legacyClones, clones...)) || !accountingGeneratedSubset(priorRules, compiled) || !accountingGeneratedSubset(priorBalancers, generatedBalancers) {
		return fmt.Errorf("reserved accounting tags conflict with custom or edited routing; review configuration before migration")
	}
	root[routeKey] = route
	root["outbounds"] = append(originals, clones...)
	if xray {
		api := mapValue(root["api"])
		if api == nil {
			api = map[string]any{"tag": apiTag, "listen": plan.API}
		}
		services, _ := api["services"].([]any)
		foundStats := false
		for _, service := range services {
			if name, ok := service.(string); ok && strings.EqualFold(name, "StatsService") {
				foundStats = true
			}
		}
		if !foundStats {
			services = append(services, "StatsService")
		}
		api["services"] = services
		root["api"] = api
		root["stats"] = map[string]any{}
		policy := mapValue(root["policy"])
		if policy == nil {
			policy = map[string]any{}
		}
		system := mapValue(policy["system"])
		if system == nil {
			system = map[string]any{}
		}
		for _, key := range []string{"statsInboundUplink", "statsInboundDownlink", "statsOutboundUplink", "statsOutboundDownlink"} {
			system[key] = true
		}
		policy["system"] = system
		for _, entry := range plan.Ports {
			if entry.User == "" {
				continue
			}
			levels := mapValue(policy["levels"])
			if levels == nil {
				levels = map[string]any{}
			}
			level := mapValue(levels["0"])
			if level == nil {
				level = map[string]any{}
			}
			level["statsUserUplink"], level["statsUserDownlink"] = true, true
			levels["0"] = level
			policy["levels"] = levels
		}
		root["policy"] = policy
	} else {
		plan.API = "127.0.0.1:10086"
		experimental := mapValue(root["experimental"])
		if experimental == nil {
			experimental = map[string]any{}
		}
		if api := mapValue(experimental["v2ray_api"]); api != nil && stringValue(api["listen"]) != plan.API {
			return fmt.Errorf("existing sing-box stats API requires manual integration")
		}
		var ins, outs []string
		for _, entry := range plan.Ports {
			ins = append(ins, entry.Inbound)
			outs = append(outs, entry.Outbounds...)
		}
		experimental["v2ray_api"] = map[string]any{"listen": plan.API, "stats": map[string]any{"enabled": true, "inbounds": ins, "outbounds": outs}}
		root["experimental"] = experimental
		if marked {
			delete(experimental, "v2ray_api")
			if len(experimental) == 0 {
				delete(root, "experimental")
			}
			plan.API = ""
		}
	}
	for _, entry := range plan.Ports {
		if entry.Port == 10085 || entry.Port == 10086 {
			return fmt.Errorf("listener conflicts with local accounting API")
		}
	}
	return nil
}

// Only a plain, single-inbound fallback is an editable outbound binding.
// Conditional policy routes and internal/generated exits keep their meaning.
func accountingBoundInbound(rule map[string]any, xray bool) string {
	inKey, targetKey, actionKey := "inbound", "outbound", "action"
	if xray {
		inKey, targetKey, actionKey = "inboundTag", "outboundTag", "type"
		if rule[actionKey] != "field" {
			return ""
		}
		if rule["balancerTag"] != nil && rule[targetKey] != nil {
			return ""
		}
	} else if action := stringValue(rule[actionKey]); action != "" && action != "route" {
		return ""
	}
	for key := range rule {
		if key != inKey && key != targetKey && key != actionKey && !(xray && key == "balancerTag") {
			return ""
		}
	}
	if tag, ok := rule[inKey].(string); ok && !xray {
		return tag
	}
	if tags, ok := rule[inKey].([]any); ok && len(tags) == 1 {
		return stringValue(tags[0])
	}
	return ""
}

func accountingMultiplexDisabled(value any) bool {
	// An explicitly disabled option is common in imported protocol outbounds.
	// Preserve it verbatim, but do not infer disabled from an unknown/default mode.
	return value == nil || mapValue(value)["enabled"] == false
}

func accountingGeneratedSubset(previous, current []any) bool {
	allowed := map[string]bool{}
	for _, value := range current {
		data, _ := json.Marshal(value)
		allowed[string(data)] = true
	}
	for _, value := range previous {
		data, _ := json.Marshal(value)
		if !allowed[string(data)] {
			return false
		}
	}
	return true
}

func accountingRuleMatches(raw any, tag string) bool {
	if raw == nil {
		return true
	}
	if value, ok := raw.(string); ok {
		return value == tag
	}
	if values, ok := raw.([]any); ok {
		for _, v := range values {
			if v == tag {
				return true
			}
		}
		return len(values) == 0
	}
	return false
}

func cloneAccountingObject(value map[string]any) map[string]any {
	data, _ := json.Marshal(value)
	var clone map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	_ = decoder.Decode(&clone)
	return clone
}
