package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUIHandler(t *testing.T) {
	handler := uiHandler()

	t.Run("GET / returns 200 with HTML", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		handler.ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", w.Code)
		}

		ct := w.Header().Get("Content-Type")
		if !strings.Contains(ct, "text/html") {
			t.Errorf("expected Content-Type to contain 'text/html', got %s", ct)
		}

		// The status script is part of the page: the checks on its code look at both files.
		body := w.Body.String()
		sw := httptest.NewRecorder()
		handler.ServeHTTP(sw, httptest.NewRequest("GET", "/status.js", nil))
		body += sw.Body.String()
		if !strings.Contains(body, "<title>mdt</title>") {
			t.Error("expected body to contain '<title>mdt</title>'")
		}

		if !strings.Contains(body, "/api/status") {
			t.Error("expected body to contain '/api/status'")
		}

		if !strings.Contains(body, "/topology.js") {
			t.Error("expected body to contain '/topology.js'")
		}

		if !strings.Contains(body, "drop-shadow(0 0 6px var(--ok))") {
			t.Error("expected body to contain status glow rule")
		}

		if !strings.Contains(body, "id=\"topologyView\"") {
			t.Error("expected body to contain 'id=\"topologyView\"'")
		}

		if !strings.Contains(body, "id=\"topologySvg\"") {
			t.Error("expected body to contain 'id=\"topologySvg\"'")
		}

		for _, want := range []string{"id=\"tabOverview\"", "id=\"tabSystem\"", "id=\"tabMetrics\"", "<label>Metric name", "id=\"fName\"", "id=\"metricsBody\"", "/api/metrics"} {
			if !strings.Contains(body, want) {
				t.Errorf("expected body to contain %q", want)
			}
		}

		if !strings.Contains(body, `class="version">v`+version+"</span>") || strings.Contains(body, "__VERSION__") {
			t.Error("expected body to show the version")
		}

		if !strings.Contains(body, "function renderTopology") {
			t.Error("expected body to contain 'function renderTopology'")
		}

		if !strings.Contains(body, "createElementNS") {
			t.Error("expected body to contain 'createElementNS'")
		}

		if !strings.Contains(body, "buildTopology(") {
			t.Error("expected body to contain 'buildTopology('")
		}

		if !strings.Contains(body, "id=\"topologyLegend\"") {
			t.Error("expected body to contain 'id=\"topologyLegend\"'")
		}

		if !strings.Contains(body, "edge-error") {
			t.Error("expected body to contain 'edge-error'")
		}

		if !strings.Contains(body, "st-no-data") {
			t.Error("expected body to contain 'st-no-data'")
		}

		if !strings.Contains(body, "id=\"topologyTooltip\"") {
			t.Error("expected body to contain 'id=\"topologyTooltip\"'")
		}

		// A target node opens the target's drawer; the rows of the Targets table are keyed by name.
		for _, want := range []string{"window.openItem(\"overview\"", "dataset.key", "statusupdate"} {
			if !strings.Contains(body, want) {
				t.Errorf("expected body to contain %q", want)
			}
		}

		if !strings.Contains(body, "closest(") {
			t.Error("expected body to contain 'closest('")
		}

		if !strings.Contains(body, "class=\"tooltip\"") {
			t.Error("expected body to contain 'class=\"tooltip\"'")
		}

		if !strings.Contains(body, "id=\"hostsPanel\"") {
			t.Error("expected body to contain 'id=\"hostsPanel\"'")
		}

		if !strings.Contains(body, "id=\"hostsTable\"") {
			t.Error("expected body to contain 'id=\"hostsTable\"'")
		}

		if !strings.Contains(body, "id=\"hostsSummary\"") {
			t.Error("expected body to contain 'id=\"hostsSummary\"'")
		}

		if !strings.Contains(body, "function renderHosts") {
			t.Error("expected body to contain 'function renderHosts'")
		}

		if !strings.Contains(body, "function hostDrawer") {
			t.Error("expected body to contain 'function hostDrawer'")
		}

		if !strings.Contains(body, "level-crit") {
			t.Error("expected body to contain 'level-crit'")
		}

		if !strings.Contains(body, "level-warn") {
			t.Error("expected body to contain 'level-warn'")
		}

		// Test that legend includes all required status classes
		if !strings.Contains(body, "st-waiting") {
			t.Error("expected body to contain 'st-waiting' for legend")
		}

		if !strings.Contains(body, "st-stale") {
			t.Error("expected body to contain 'st-stale' for legend")
		}

		if !strings.Contains(body, "st-no-data") {
			t.Error("expected body to contain 'st-no-data' for legend")
		}

		// Test that legend dot CSS rules are defined for all statuses
		if !strings.Contains(body, ".legend-dot.ok") {
			t.Error("expected body to contain '.legend-dot.ok' CSS rule")
		}

		if !strings.Contains(body, ".legend-dot.waiting") {
			t.Error("expected body to contain '.legend-dot.waiting' CSS rule")
		}

		if !strings.Contains(body, ".legend-dot.stale") {
			t.Error("expected body to contain '.legend-dot.stale' CSS rule")
		}

		if !strings.Contains(body, ".legend-dot.no-data") {
			t.Error("expected body to contain '.legend-dot.no-data' CSS rule")
		}

		if !strings.Contains(body, ".legend-dot.error") {
			t.Error("expected body to contain '.legend-dot.error' CSS rule")
		}

		// Test that SVG text elements have fill rules in CSS
		if !strings.Contains(body, ".node text {") {
			t.Error("expected body to contain '.node text {' CSS rule")
		}

		// Check for fill in node text rule
		if !strings.Contains(body, "fill: var(--text)") {
			t.Error("expected body to contain 'fill: var(--text)' in node text rule")
		}

		// Test that SVG heading text has explicit fill color set
		if !strings.Contains(body, "text.setAttribute(\"fill\"") {
			t.Error("expected body to contain setAttribute for SVG text fill")
		}

		// Test that arrowhead markers are defined with proper colors
		if !strings.Contains(body, "arrowhead-normal") {
			t.Error("expected body to contain 'arrowhead-normal' marker")
		}

		if !strings.Contains(body, "arrowhead-error") {
			t.Error("expected body to contain 'arrowhead-error' marker")
		}

		if !strings.Contains(body, "arrowhead-stale") {
			t.Error("expected body to contain 'arrowhead-stale' marker")
		}

		// Test favicon link is present
		if !strings.Contains(body, "rel=\"icon\"") {
			t.Error("expected body to contain 'rel=\"icon\"'")
		}

		if !strings.Contains(body, "image/svg+xml") {
			t.Error("expected body to contain 'image/svg+xml'")
		}

		// Test new logo has the green circle
		if !strings.Contains(body, "%2334d399") {
			t.Error("expected body to contain green color '%2334d399' in favicon")
		}

		// Test header logo has the green circle (in unencoded form in the SVG)
		if !strings.Contains(body, "fill=\"#34d399\"") {
			t.Error("expected body to contain green color 'fill=\"#34d399\"' in header logo")
		}

		// Test old netanchor logo patterns are gone
		if strings.Contains(body, "M32 16 V34") {
			t.Error("expected old netanchor logo pattern 'M32 16 V34' to be gone")
		}

		if strings.Contains(body, "M32 34 L16 48") {
			t.Error("expected old netanchor logo pattern 'M32 34 L16 48' to be gone")
		}

		if strings.Contains(body, "M32 34 L48 48") {
			t.Error("expected old netanchor logo pattern 'M32 34 L48 48' to be gone")
		}

		if strings.Contains(body, "M32 34 V52") {
			t.Error("expected old netanchor logo pattern 'M32 34 V52' to be gone")
		}
	})

	t.Run("GET /topology.js returns 200 with JavaScript", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/topology.js", nil)
		handler.ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", w.Code)
		}

		ct := w.Header().Get("Content-Type")
		if !strings.Contains(ct, "javascript") {
			t.Errorf("expected Content-Type to contain 'javascript', got %s", ct)
		}

		body := w.Body.String()
		if !strings.Contains(body, "buildTopology") {
			t.Error("expected body to contain 'buildTopology'")
		}
	})

	t.Run("GET /nope returns 404", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/nope", nil)
		handler.ServeHTTP(w, r)

		if w.Code != http.StatusNotFound {
			t.Errorf("expected status 404, got %d", w.Code)
		}
	})

	t.Run("GET /topology.jsx returns 404", func(t *testing.T) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/topology.jsx", nil)
		handler.ServeHTTP(w, r)

		if w.Code != http.StatusNotFound {
			t.Errorf("expected status 404, got %d", w.Code)
		}
	})
}

// TestSinglePage: one page at "/" holds the status and the settings menus; the old /manager page is gone.
func TestSinglePage(t *testing.T) {
	handler := uiHandler()
	for _, path := range []string{"/status.js", "/manager.js"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d, want 200", path, w.Code)
		}
	}
	for _, path := range []string{"/manager", "/manager.html"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, w.Code)
		}
	}
	page := string(indexHTML)
	for _, want := range []string{
		`src="/status.js"`, `src="/manager.js"`, `aria-label="Site menu"`,
		`id="statusMenu"`, `<h2>Status</h2>`, `id="settingsMenu"`, `<h2>Settings</h2>`,
		`data-tab="overview"`, `data-tab="profiles"`, `data-tab="connections"`, `id="loginBtn"`,
		`id="tabConnections"`, `id="connNetbox"`, `id="connSplunk"`, `id="netbox"`, `id="otel"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %s", want)
		}
	}
	if strings.Contains(page, "__VERSION__") || strings.Contains(page, `href="/manager"`) {
		t.Error("page still has the version placeholder or a link to /manager")
	}
	// The header title, the sidebar toggle and the KPI row of the status tabs.
	for _, want := range []string{`id="pageTitle"`, `id="pageSubtitle"`, `id="navToggle"`, `id="app"`, `id="kpiTargets"`, `id="kpiComponents"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %s", want)
		}
	}
	// Every colour comes from a token: a var(--fg) would be an undefined custom property.
	if strings.Contains(page, "var(--fg)") {
		t.Error("page uses the undefined var(--fg)")
	}
}
