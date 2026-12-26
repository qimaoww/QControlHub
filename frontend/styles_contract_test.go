package frontend

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestMotionSystemCoversWorkspaceInteractions(t *testing.T) {
	styles := string(mustReadFrontendFile(t, "analytics/theme.css"))
	for _, required := range []string{
		".a-dialog::backdrop", "@keyframes analytics-scrim", ".a-button[aria-busy=\"true\"]",
		"@media (prefers-reduced-motion: reduce)", "animation: none !important; transition: none !important; scroll-behavior: auto !important",
		":root[data-ui-theme=\"analytics\"][data-theme-motion=\"off\"]",
	} {
		if !strings.Contains(styles, required) {
			t.Errorf("native motion styles missing %q", required)
		}
	}
	motion := frontendSources(t, "analytics/motion.js", "modules/theme-lifecycle.js")
	for _, required := range []string{
		"!scope.enabled()", "scope.onSuspend(cancel)", "observer.disconnect(); cancel()",
		"seenMessages", "messages.get(element)", "clearTails(); seenMessages.delete",
		"beforetoggle", "validationMessage", "active.get(element)",
	} {
		if !strings.Contains(motion, required) {
			t.Errorf("native motion lifecycle missing %q", required)
		}
	}
	if strings.Contains(motion, `"page-follow"`) || strings.Contains(motion, `reveal(element, "page")`) {
		t.Error("route entrance must not fade or translate mounted page content")
	}
	live := frontendSources(t, "analytics/live-dom.js", "analytics/config-studio.js")
	for _, required := range []string{
		"if (current.data !== fresh.data)", "if (control) return current;", "if (current.childNodes[index] !== child)",
		"current.reconcileTable?.(fresh)", "const retained = new Set(children)",
	} {
		if !strings.Contains(live, required) {
			t.Errorf("stable native updates missing %q", required)
		}
	}
	// Retain real animation/refresh behavior coverage in the existing browser
	// suites; retired CSS keyframe names cannot prove the shipped runtime works.
	suites := frontendSources(t, "agents_browser_runtime.mjs", "browser/motion.mjs", "browser/native-motion.mjs")
	for _, required := range []string{"import { testMotionRuntime }", "testMotionRuntime", "analytics"} {
		if !strings.Contains(suites, required) {
			t.Errorf("native motion regressions missing %q", required)
		}
	}
	for _, forbidden := range []string{".workspace-main.page-enter", ".qch-reconcile-enter", "@keyframes qch-nav-active"} {
		if strings.Contains(styles, forbidden) {
			t.Errorf("retired refresh entrance remains: %s", forbidden)
		}
	}
}

func TestStartupAndAnalyticsShareVersionedInterFont(t *testing.T) {
	const font = "inter-list-latin.woff2"
	content := mustReadFrontendFile(t, "analytics/fonts/"+font)
	version := fmt.Sprintf("%x", sha256.Sum256(content))[:16]
	for sheet, prefix := range map[string]string{
		"startup.css":              "./analytics/fonts/",
		"analytics/theme-base.css": "./fonts/",
		"analytics/theme.css":      "./fonts/",
	} {
		css := string(mustReadFrontendFile(t, sheet))
		want := `url("` + prefix + font + `?v=` + version + `")`
		if strings.Count(css, font) != 1 || !strings.Contains(css, want) {
			t.Errorf("%s must reference the single content-versioned Inter asset %s", sheet, want)
		}
	}
}

func TestNativeConsoleStylesRemainExact(t *testing.T) {
	styles := mustReadFrontendFile(t, "analytics/theme.css")
	// Pin the generated surface after browser review of the desktop and mobile workspaces.
	const expected = "bafa88e50ffb01a39f387a90d86b0e697509afd80a60fb5a2acfec4e935f3dba"
	if actual := fmt.Sprintf("%x", sha256.Sum256(styles)); actual != expected {
		t.Fatalf("native theme hash = %s, want approved surface %s", actual, expected)
	}
	for _, required := range []string{".a-dialog", ".a-dialog::backdrop", ".a-code", ".a-button", ".a-form-grid", ".a-dash-kpis", ".a-dash-ops-row", ".a-flux-split", ".a-lm-stage", ".a-topo-inspector", "min-height: 44px", "overflow-wrap: anywhere"} {
		if !strings.Contains(string(styles), required) {
			t.Errorf("native console styles missing %q", required)
		}
	}
}

func TestGlobeStylesMatchReviewedTopology(t *testing.T) {
	styles := string(mustReadFrontendFile(t, "analytics/theme-source.css"))
	// The stage title and zoom toolbar sit outside the globe rendering surface.
	start := strings.Index(styles, ".a-lm {")
	tools := strings.Index(styles, ".a-lm-overlay-tools {")
	hint := strings.Index(styles, ".a-lm-drag-hint {\n")
	end := strings.Index(styles, "/* Right inspection rail (#dashboard & #topology) */")
	if start < 0 || tools <= start || hint <= tools || end <= hint {
		t.Fatal("missing the original PR #414 globe styles")
	}
	const expected = "a1df0d1e97c24d8c7c5840f2e1489efe5e813fe6bd347f3e24868dee36a3a127"
	if actual := fmt.Sprintf("%x", sha256.Sum256([]byte(styles[start:tools]+styles[hint:end]))); actual != expected {
		t.Fatalf("reviewed globe styles changed: got %s", actual)
	}
}
