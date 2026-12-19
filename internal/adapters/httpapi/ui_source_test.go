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
