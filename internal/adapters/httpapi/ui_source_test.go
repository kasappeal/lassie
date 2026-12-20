package httpapi_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func uiFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("ui", name))
	if err != nil {
		t.Fatalf("read ui/%s: %v", name, err)
	}
	return string(data)
}

func uiSource(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir("ui")
	if err != nil {
		t.Fatalf("read ui directory: %v", err)
	}
	var jsFiles []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".js") {
			jsFiles = append(jsFiles, entry.Name())
		}
	}
	sort.Strings(jsFiles)

	var b strings.Builder
	b.WriteString(uiFile(t, "styles.css"))
	b.WriteString(uiFile(t, "index.html"))
	for _, name := range jsFiles {
		b.WriteString(uiFile(t, name))
	}
	return b.String()
}

func TestUIDoctorGateSource(t *testing.T) {
	main := uiFile(t, "main.js")
	bootstrap, err := extractJSFunction(main, "bootstrap")
	if err != nil {
		t.Fatalf("extract bootstrap: %v", err)
	}
	doctorIdx := strings.Index(bootstrap, "/v1/doctor")
	fetchIdx := strings.Index(bootstrap, "fetchDoctorReport(")
	if doctorIdx < 0 || fetchIdx < 0 {
		t.Fatalf("bootstrap must mention /v1/doctor and call fetchDoctorReport: %s", bootstrap)
	}
	for _, call := range []string{"pollAll(", "connectEventStream(", "renderRoute("} {
		callIdx := strings.Index(bootstrap, call)
		if callIdx < 0 {
			t.Errorf("bootstrap missing %s", call)
			continue
		}
		if doctorIdx > callIdx || fetchIdx > callIdx {
			t.Errorf("doctor check must precede %s in bootstrap", call)
		}
	}

	entries, err := os.ReadDir("ui")
	if err != nil {
		t.Fatalf("read ui directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		source := uiFile(t, entry.Name())
		for lineNo, line := range strings.Split(source, "\n") {
			if line == "" || line[0] == ' ' || line[0] == '\t' {
				continue
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if strings.HasPrefix(trimmed, "await ") || strings.Contains(trimmed, " await ") {
				t.Errorf("%s:%d has top-level await: %s", entry.Name(), lineNo+1, line)
			}
		}
	}

	router := uiFile(t, "router.js")
	for _, name := range []string{"renderRoute", "handleHashChange"} {
		fn, err := extractJSFunction(router, name)
		if err != nil {
			t.Fatalf("extract %s: %v", name, err)
		}
		if !strings.Contains(fn, "if (state.doctorFailed) return;") {
			t.Errorf("%s must guard on state.doctorFailed: %s", name, fn)
		}
	}

	keyboard := uiFile(t, "keyboard.js")
	handler, err := extractJSFunction(keyboard, "handleBoardKeydown")
	if err != nil {
		t.Fatalf("extract handleBoardKeydown: %v", err)
	}
	if !strings.Contains(handler, "state.doctorFailed") || !strings.Contains(handler, `e.key !== "Escape"`) {
		t.Errorf("keyboard handler must guard on state.doctorFailed except Escape: %s", handler)
	}
}
