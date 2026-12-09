package core

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	CoreVersionStable      = "stable"
	CoreVersionDevelopment = "development"
)

var exactCoreVersionPattern = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}(?:-[0-9A-Za-z][0-9A-Za-z.-]{0,31})?$`)

// FormatCoreVersion extracts the release label from a core's version banner.
// Keep the label intact: development builds need not use semantic versions.
func FormatCoreVersion(engine Engine, raw string) string {
	words := strings.Fields(raw)
	for len(words) > 0 {
		prefix := strings.ToLower(words[0])
		switch {
		case prefix == "version", prefix == string(engine):
			words = words[1:]
			if engine == EngineMihomo && prefix == string(engine) && len(words) > 0 && strings.EqualFold(words[0], "meta") {
				words = words[1:]
			}
		case engine == EngineMihomo && (prefix == "clash" || prefix == "clash.meta"),
			engine == EngineShadowsocksRust && (prefix == "shadowsocks" || prefix == "shadowsocks-rust"):
			words = words[1:]
		default:
			version := words[0]
			switch {
			case strings.EqualFold(version, "unknown"):
				return ""
			case version[0] >= '0' && version[0] <= '9':
				return "v" + version
			case len(version) > 1 && version[0] == 'V' && version[1] >= '0' && version[1] <= '9':
				return "v" + version[1:]
			default:
				return version
			}
		}
	}
	return ""
}

// NormalizeCoreVersionSelector accepts one of the two managed release
// channels or an exact upstream version. URLs, paths and command fragments are
// intentionally not part of this wire format.
func NormalizeCoreVersionSelector(value string) (string, error) {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case CoreVersionStable:
		return CoreVersionStable, nil
	case CoreVersionDevelopment, "dev", "prerelease":
		return CoreVersionDevelopment, nil
	}
	value = strings.TrimPrefix(value, "v")
	if len(value) > 64 || !exactCoreVersionPattern.MatchString(value) {
		return "", errors.New("内核版本必须选择稳定版、开发版，或填写类似 1.19.0 / 1.14.0-beta.1 的完整版本号")
	}
	return value, nil
}

// CoreSource identifies the publication source for a managed core. It is only
// meaningful for Mihomo development builds; an omitted source means the default
// official repository and is backward compatible.
type CoreSource string

const (
	CoreSourceOfficial CoreSource = "official"
	CoreSourceMirror   CoreSource = "mirror"
)

func (source CoreSource) Valid() bool {
	return source == CoreSourceOfficial || source == CoreSourceMirror
}

// NormalizeCoreSource validates a release source choice. For Mihomo development
// an omitted value is the legacy documented default and is collapsed to the
// explicit official source so persistence, reuse, retry, and display share one
// effective-source semantic. A source value is only accepted for Mihomo
// development builds; any other combination is rejected so the Agent can fail
// closed instead of silently switching repositories.
func NormalizeCoreSource(engine Engine, selector, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if engine != EngineMihomo || selector != CoreVersionDevelopment {
		if raw != "" {
			return "", errors.New("内核来源仅适用于 Mihomo 开发版安装")
		}
		return "", nil
	}
	if raw == "" {
		return string(CoreSourceOfficial), nil
	}
	if !CoreSource(raw).Valid() {
		return "", fmt.Errorf("不支持的内核来源 %q", raw)
	}
	return string(CoreSource(raw)), nil
}
