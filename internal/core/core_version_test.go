package core

import "testing"

func TestFormatCoreVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		engine    Engine
		raw, want string
	}{
		{EngineMihomo, " Mihomo Meta v1.19.34 linux amd64 with go1.26.11 Wed Nov 11 06:48:49 UTC 2026 ", "v1.19.34"},
		{EngineMihomo, "Clash.Meta V1.19.34-rc.2+3d12ab linux amd64", "v1.19.34-rc.2+3d12ab"},
		{EngineMihomo, "Clash alpha-3d12ab", "alpha-3d12ab"},
		{EngineMihomo, "Mihomo Meta Prerelease-Alpha", "Prerelease-Alpha"},
		{EngineSingBox, "sing-box  version\t1.14.4\nTags: with_quic", "v1.14.4"},
		{EngineSingBox, "sing-box sing-box version 1.12.0-beta.1", "v1.12.0-beta.1"},
		{EngineXray, "Xray 26.2.6 (Xray, Penetrates Everything.) 5a229d1 (go1.26.1 linux/amd64)", "v26.2.6"},
		{EngineShadowsocksRust, "shadowsocks 1.25.0", "v1.25.0"},
		{EngineShadowsocksRust, "ss-rust shadowsocks-rust version 1.25.0-alpha", "v1.25.0-alpha"},
		{EngineMihomo, "1.19.30", "v1.19.30"},
		{EngineMihomo, "development-kept", "development-kept"},
		{EngineMihomo, " \tUnKnOwN\n", ""},
		{EngineMihomo, "Mihomo Meta", ""},
		{EngineMihomo, " ", ""},
	} {
		if got := FormatCoreVersion(test.engine, test.raw); got != test.want {
			t.Errorf("FormatCoreVersion(%q, %q) = %q, want %q", test.engine, test.raw, got, test.want)
		}
		if got := FormatCoreVersion(test.engine, test.want); got != test.want {
			t.Errorf("FormatCoreVersion is not idempotent for %q: %q", test.want, got)
		}
	}
}

func TestNormalizeCoreVersionSelector(t *testing.T) {
	t.Parallel()
	for input, expected := range map[string]string{
		"stable": CoreVersionStable, " DEVELOPMENT ": CoreVersionDevelopment,
		"dev": CoreVersionDevelopment, "v1.19.29": "1.19.29", "1.14.0-beta.3": "1.14.0-beta.3",
	} {
		if actual, err := NormalizeCoreVersionSelector(input); err != nil || actual != expected {
			t.Errorf("NormalizeCoreVersionSelector(%q) = %q, %v; want %q", input, actual, err, expected)
		}
	}
	for _, input := range []string{"", "latest", "https://example.com/core", "1.2", "1.2.3;reboot", "../1.2.3", "Prerelease-Alpha"} {
		if _, err := NormalizeCoreVersionSelector(input); err == nil {
			t.Errorf("NormalizeCoreVersionSelector(%q) unexpectedly succeeded", input)
		}
	}
}

func TestNormalizeCoreSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		engine   Engine
		selector string
		source   string
		want     string
		wantErr  bool
	}{
		{name: "omitted defaults to official", engine: EngineMihomo, selector: CoreVersionDevelopment, source: "", want: string(CoreSourceOfficial)},
		{name: "mihomo development official", engine: EngineMihomo, selector: CoreVersionDevelopment, source: string(CoreSourceOfficial), want: string(CoreSourceOfficial)},
		{name: "mihomo development mirror", engine: EngineMihomo, selector: CoreVersionDevelopment, source: string(CoreSourceMirror), want: string(CoreSourceMirror)},
		{name: "mirror rejected for stable", engine: EngineMihomo, selector: CoreVersionStable, source: string(CoreSourceMirror), wantErr: true},
		{name: "mirror rejected for xray", engine: EngineXray, selector: CoreVersionDevelopment, source: string(CoreSourceMirror), wantErr: true},
		{name: "unknown source rejected", engine: EngineMihomo, selector: CoreVersionDevelopment, source: "private", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := NormalizeCoreSource(test.engine, test.selector, test.source)
			if test.wantErr {
				if err == nil {
					t.Fatalf("NormalizeCoreSource() = %q, nil; want error", got)
				}
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("NormalizeCoreSource() = %q, %v; want %q", got, err, test.want)
			}
		})
	}
}
