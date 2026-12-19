package httpapi_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

func copyUIModules(t *testing.T) (string, []string) {
	t.Helper()
	entries, err := os.ReadDir("ui")
	if err != nil {
		t.Fatalf("read ui directory: %v", err)
	}
	dir := t.TempDir()
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}
		data, err := os.ReadFile(filepath.Join("ui", entry.Name()))
		if err != nil {
			t.Fatalf("read ui/%s: %v", entry.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o644); err != nil {
			t.Fatalf("copy ui/%s: %v", entry.Name(), err)
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{\"type\":\"module\"}\n"), 0o644); err != nil {
		t.Fatalf("write package.json: %v", err)
	}
	return dir, names
}

func TestUIModuleGraph(t *testing.T) {
	dir, names := copyUIModules(t)
	known := make(map[string]bool, len(names))
	for _, name := range names {
		known[name] = true
	}
	if !known["main.js"] {
		t.Fatal("ui/main.js is missing")
	}

	importRE := regexp.MustCompile(`^import\b.*["']\./([^"']+)["']`)
	imports := make(map[string][]string, len(names))
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read copied %s: %v", name, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "import ") {
				continue
			}
			match := importRE.FindStringSubmatch(line)
			if match == nil {
				t.Errorf("%s has an import line without a relative ./module specifier: %q", name, line)
				continue
			}
			target := match[1]
			if !known[target] {
				t.Errorf("%s imports unknown module %q", name, target)
			}
			imports[name] = append(imports[name], target)
		}
	}

	visited := map[string]bool{"main.js": true}
	queue := []string{"main.js"}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range imports[cur] {
			if visited[next] {
				continue
			}
			visited[next] = true
			queue = append(queue, next)
		}
	}
	var orphans []string
	for _, name := range names {
		if !visited[name] {
			orphans = append(orphans, name)
		}
	}
	if len(orphans) > 0 {
		t.Errorf("modules not reachable from main.js: %s", strings.Join(orphans, ", "))
	}

	for _, leaf := range []string{"state.js", "format.js"} {
		if len(imports[leaf]) != 0 {
			t.Errorf("%s must be a leaf module with no imports, got %v", leaf, imports[leaf])
		}
	}
}

func TestUIModulesAvoidGlobalsAndInlineHandlers(t *testing.T) {
	dir, names := copyUIModules(t)
	windowAssignRE := regexp.MustCompile(`\bwindow(?:\.[A-Za-z_$][A-Za-z0-9_$]*|\[[^\]]+\])\s*=`)
	inlineHandlerRE := regexp.MustCompile(`\bon[a-z]+\s*=\s*["']`)
	exportDefaultRE := regexp.MustCompile(`\bexport\s+default\b`)
	exportLetRE := regexp.MustCompile(`\bexport\s+let\b`)

	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read copied %s: %v", name, err)
		}
		src := string(data)
		for _, loc := range windowAssignRE.FindAllStringIndex(src, -1) {
			if loc[1] < len(src) && src[loc[1]] == '=' {
				continue
			}
			t.Errorf("%s assigns to window.%s", name, src[loc[0]:loc[1]])
		}
		if match := inlineHandlerRE.FindString(src); match != "" {
			t.Errorf("%s contains an inline handler attribute: %q", name, match)
		}
		if match := exportDefaultRE.FindString(src); match != "" {
			t.Errorf("%s contains forbidden %q", name, match)
		}
		if match := exportLetRE.FindString(src); match != "" {
			t.Errorf("%s contains forbidden %q", name, match)
		}
	}
}

func TestUIModulesLoadInNode(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	dir, _ := copyUIModules(t)
	script := `import { pathToFileURL } from "node:url";

const makeStub = () => {
  let stub;
  const target = function () {};
  stub = new Proxy(target, {
    get(_target, prop) {
      if (prop === Symbol.toPrimitive) return () => "";
      if (prop === "then") return undefined;
      return stub;
    },
    set() { return true; },
    apply() { return stub; },
    construct() { return stub; },
    has() { return true; }
  });
  return stub;
};

const stub = makeStub();
globalThis.document = stub;
globalThis.window = stub;
globalThis.localStorage = stub;
globalThis.EventSource = stub;
globalThis.Notification = stub;
globalThis.fetch = () => new Promise(() => {});

try {
  await import(pathToFileURL(process.argv[2]).href);
  process.exit(0);
} catch (err) {
  console.error(err);
  process.exit(1);
}
`
	scriptPath := filepath.Join(dir, "load.mjs")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatalf("write node load script: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodePath, scriptPath, filepath.Join(dir, "main.js"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("module load check failed: %v\n%s", err, string(out))
	}
}
