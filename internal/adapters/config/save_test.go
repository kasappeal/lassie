package config_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/app"
)

func writeStoreConfig(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

const storeFixture = `# top comment
version: 1

harnesses:
  pi:
    type: pi

# defaults head
defaults:
  harness: pi # defaults line
  executor: fake
  coordinator:
    harness: pi

# projects head comment
projects:
  # alpha head
  alpha: # alpha line
    path: /projects/alpha
    worktree: true
    coordinator: lead
    workflows: [quick-fix, refactor]
    setup_script: scripts/setup.sh
    step_script: /bin/step
    teardown_script: scripts/teardown.sh

  # zeta head
  zeta:
    path: /projects/zeta
    worktree: false

# limits footer
limits:
  max_parallel_runs: 3
coordinators:
  lead:
    prompt: You are the lead.
`

func TestConfigStore_Catalog(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	entries, err := store.Catalog()
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(entries) != 2 || entries[0].Name != "alpha" || entries[1].Name != "zeta" {
		t.Fatalf("Catalog() = %+v, want alpha then zeta", entries)
	}
	raw, _ := os.ReadFile(path)
	alpha := entries[0]
	if alpha.Path != "/projects/alpha" || alpha.WorktreeMode != "always" || alpha.Coordinator != "lead" {
		t.Errorf("alpha entry = %+v", alpha)
	}
	if strings.Join(alpha.Workflows, ",") != "quick-fix,refactor" {
		t.Errorf("alpha workflows = %v", alpha.Workflows)
	}
	if alpha.Scripts != (app.ProjectScripts{SetupScript: "scripts/setup.sh", StepScript: "/bin/step", TeardownScript: "scripts/teardown.sh"}) {
		t.Errorf("alpha scripts = %+v", alpha.Scripts)
	}
	if !alpha.Valid || len(alpha.Diagnostics) != 0 || alpha.Revision != sha256Hex(raw) || alpha.Modified == "" || alpha.ConfigPath != path {
		t.Errorf("alpha metadata = %+v", alpha)
	}
	zeta := entries[1]
	if zeta.Path != "/projects/zeta" || zeta.WorktreeMode != "never" || zeta.Coordinator != "" || len(zeta.Workflows) != 0 {
		t.Errorf("zeta entry = %+v", zeta)
	}

	got, err := store.Get("alpha")
	if err != nil {
		t.Fatalf("Get(alpha) error: %v", err)
	}
	if got.Revision != alpha.Revision || got.Name != "alpha" {
		t.Errorf("Get(alpha) = %+v", got)
	}
	if _, err := store.Get("missing"); !errors.Is(err, app.ErrProjectNotFound) {
		t.Errorf("Get(missing) error = %v, want ErrProjectNotFound", err)
	}
}

func TestConfigStore_CatalogReportsInvalidConfig(t *testing.T) {
	path := writeStoreConfig(t, "version: 1\nprojects:\n  alpha:\n    path: relative\n", 0o600)
	entries, err := config.NewConfigStore(path).Catalog()
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(entries) != 1 || entries[0].Valid || len(entries[0].Diagnostics) == 0 {
		t.Fatalf("Catalog() = %+v, want invalid entry with diagnostic", entries)
	}
}

func TestConfigStore_Create_AppendsLast(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	created, err := store.Create(app.ProjectCandidate{
		Name:      "middle",
		Path:      "/projects/middle",
		Workflows: []string{"quick-fix"},
	})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if !created.Valid || created.WorktreeMode != "auto" {
		t.Errorf("Create() entry = %+v", created)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	if !strings.HasSuffix(text, "\n") {
		t.Error("updated config lost trailing newline")
	}
	alphaIdx := strings.Index(text, "alpha:")
	zetaIdx := strings.Index(text, "zeta:")
	middleIdx := strings.Index(text, "middle:")
	if !(alphaIdx < zetaIdx && zetaIdx < middleIdx) {
		t.Errorf("project order wrong: alpha=%d zeta=%d middle=%d\n%s", alphaIdx, zetaIdx, middleIdx, text)
	}
	if !strings.Contains(text, "# projects head comment") || !strings.Contains(text, "# alpha head") || !strings.Contains(text, "# zeta head") {
		t.Errorf("comments lost:\n%s", text)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load(created) error: %v", err)
	}
	if loaded.Projects["middle"].Path != "/projects/middle" {
		t.Errorf("loaded middle = %+v", loaded.Projects["middle"])
	}
	if _, err := store.Create(app.ProjectCandidate{Name: "alpha", Path: "/duplicate"}); !errors.Is(err, app.ErrProjectExists) {
		t.Errorf("duplicate Create() error = %v, want ErrProjectExists", err)
	}
}

func TestConfigStore_Create_MissingProjectsKey(t *testing.T) {
	path := writeStoreConfig(t, "# header\nversion: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  executor: fake\n  coordinator:\n    harness: pi\n# trailing comment\n", 0o600)
	store := config.NewConfigStore(path)
	if _, err := store.Create(app.ProjectCandidate{Name: "first", Path: "/first"}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	if !strings.Contains(text, "# header") || !strings.Contains(text, "# trailing comment") {
		t.Errorf("existing comments lost:\n%s", text)
	}
	if !strings.Contains(text, "projects:\n  first:\n    path: /first") {
		t.Errorf("projects key not appended:\n%s", text)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if loaded.Projects["first"].Path != "/first" {
		t.Errorf("loaded = %+v", loaded.Projects)
	}
}

func TestConfigStore_Create_EmptyProjectsFlow(t *testing.T) {
	path := writeStoreConfig(t, "version: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects: {}\n", 0o600)
	if _, err := config.NewConfigStore(path).Create(app.ProjectCandidate{Name: "first", Path: "/first"}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatalf("Load() error: %v", err)
	}
}

func TestConfigStore_Update_InPlace(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	before, _ := os.ReadFile(path)
	entry, err := store.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	updated, err := store.Update(app.ProjectCandidate{
		Name:        "alpha",
		Path:        "/projects/alpha-new",
		Coordinator: "lead",
		Workflows:   []string{"quick-fix"},
	}, entry.Revision)
	if err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if updated.Path != "/projects/alpha-new" || updated.WorktreeMode != "auto" {
		t.Errorf("updated entry = %+v", updated)
	}
	after, _ := os.ReadFile(path)
	text := string(after)
	if strings.Index(text, "alpha:") > strings.Index(text, "zeta:") {
		t.Errorf("alpha moved after zeta:\n%s", text)
	}
	for _, comment := range []string{"# top comment", "# defaults head", "# projects head comment", "# alpha head", "# zeta head", "# limits footer"} {
		if !strings.Contains(text, comment) {
			t.Errorf("comment %q lost:\n%s", comment, text)
		}
	}
	if !strings.Contains(text, "# defaults line") {
		t.Errorf("sibling line comment lost:\n%s", text)
	}
	// Everything before projects and everything from the zeta head comment
	// onward (other project, limits, coordinators) stays byte-stable.
	beforeText := string(before)
	prefix := beforeText[:strings.Index(beforeText, "# projects head comment")]
	if !strings.HasPrefix(text, prefix) {
		t.Errorf("prefix before projects changed:\nwant %q\ngot prefix %q", prefix, text[:len(prefix)])
	}
	suffixStart := "# zeta head"
	// The zeta block and everything after it must match byte for byte.
	beforeSuffix := beforeText[strings.Index(beforeText, suffixStart):]
	projectSuffix := beforeSuffix[:strings.Index(beforeSuffix, "# limits footer")]
	// Blank lines before limits belong to the projection separator.
	afterZetaIdx := strings.Index(text, suffixStart)
	if afterZetaIdx < 0 || !strings.HasPrefix(text[afterZetaIdx:], projectSuffix) {
		t.Errorf("zeta block changed:\nwant %q\ngot %q", projectSuffix, text[afterZetaIdx:])
	}
	limitsIdx := strings.Index(beforeText, "# limits footer")
	if !strings.HasSuffix(text, beforeText[limitsIdx:]) {
		t.Errorf("entries after projects changed:\nwant %q\ngot %q", beforeText[limitsIdx:], text)
	}
}

func TestConfigStore_Update_StaleAndUnknown(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	before, _ := os.ReadFile(path)
	candidate := app.ProjectCandidate{Name: "alpha", Path: "/changed"}
	if _, err := store.Update(candidate, "stale"); !errors.Is(err, app.ErrProjectStale) {
		t.Fatalf("Update(stale) error = %v, want ErrProjectStale", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Error("stale update changed the file")
	}
	if _, err := store.Update(app.ProjectCandidate{Name: "missing", Path: "/missing"}, sha256Hex(before)); !errors.Is(err, app.ErrProjectNotFound) {
		t.Errorf("Update(missing) error = %v, want ErrProjectNotFound", err)
	}
}

func TestConfigStore_Delete_RemovesOnlyEntry(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	before, _ := os.ReadFile(path)
	entry, _ := store.Get("alpha")
	if err := store.Delete("alpha", "stale"); !errors.Is(err, app.ErrProjectStale) {
		t.Fatalf("Delete(stale) error = %v, want ErrProjectStale", err)
	}
	afterStale, _ := os.ReadFile(path)
	if string(afterStale) != string(before) {
		t.Error("stale delete changed the file")
	}
	if err := store.Delete("alpha", entry.Revision); err != nil {
		t.Fatalf("Delete() error: %v", err)
	}
	text := string(mustRead(t, path))
	if strings.Contains(text, "alpha:") || strings.Contains(text, "/projects/alpha") {
		t.Errorf("alpha still present:\n%s", text)
	}
	for _, keep := range []string{"# top comment", "# defaults head", "# projects head comment", "# zeta head", "/projects/zeta", "# limits footer", "coordinators:", "lead:"} {
		if !strings.Contains(text, keep) {
			t.Errorf("delete lost %q:\n%s", keep, text)
		}
	}
	if !strings.Contains(text, "# projects head comment\nprojects:\n") {
		t.Errorf("projects key comment changed:\n%s", text)
	}
	if _, err := store.Get("alpha"); !errors.Is(err, app.ErrProjectNotFound) {
		t.Errorf("Get(deleted) error = %v", err)
	}
	if err := store.Delete("missing", entry.Revision); !errors.Is(err, app.ErrProjectNotFound) && !errors.Is(err, app.ErrProjectStale) {
		t.Errorf("Delete(missing) error = %v, want not-found or stale", err)
	}
}

func TestConfigStore_DeleteLastProject_Rejected(t *testing.T) {
	path := writeStoreConfig(t, "version: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects:\n  only:\n    path: /only\n", 0o600)
	before, _ := os.ReadFile(path)
	store := config.NewConfigStore(path)
	entry, _ := store.Get("only")
	err := store.Delete("only", entry.Revision)
	if err == nil {
		t.Fatal("Delete(last project) error = nil, want validation error")
	}
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) {
		t.Errorf("Delete(last project) error = %v, want *app.ValidationError", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Error("rejected delete changed the file")
	}
}

func TestConfigStore_WorktreeTriState(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	trueVal, falseVal := true, false
	for _, tc := range []struct {
		name     string
		worktree *bool
		wantRaw  string
		mode     string
	}{
		{name: "auto", worktree: nil, wantRaw: "", mode: "auto"},
		{name: "always", worktree: &trueVal, wantRaw: "worktree: true", mode: "always"},
		{name: "never", worktree: &falseVal, wantRaw: "worktree: false", mode: "never"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeStoreConfig(t, storeFixture, 0o600)
			store := config.NewConfigStore(path)
			entry, _ := store.Get("alpha")
			updated, err := store.Update(app.ProjectCandidate{Name: "alpha", Path: "/projects/alpha", Worktree: tc.worktree}, entry.Revision)
			if err != nil {
				t.Fatalf("Update() error: %v", err)
			}
			if updated.WorktreeMode != tc.mode {
				t.Errorf("WorktreeMode = %q, want %q", updated.WorktreeMode, tc.mode)
			}
			text := string(mustRead(t, path))
			alphaBlock := configBlock(text, "alpha:")
			if tc.wantRaw == "" && strings.Contains(alphaBlock, "worktree:") {
				t.Errorf("auto kept worktree key:\n%s", alphaBlock)
			}
			if tc.wantRaw != "" && !strings.Contains(alphaBlock, tc.wantRaw) {
				t.Errorf("missing %q:\n%s", tc.wantRaw, alphaBlock)
			}
		})
	}
	_ = path
	_ = store
}

func TestConfigStore_ScriptsSavedAsWritten(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	entry, _ := store.Get("zeta")
	updated, err := store.Update(app.ProjectCandidate{
		Name:           "zeta",
		Path:           "/projects/zeta",
		SetupScript:    "scripts/relative-setup.sh",
		StepScript:     "/absolute/step.sh",
		TeardownScript: "",
	}, entry.Revision)
	if err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if updated.Scripts.SetupScript != "scripts/relative-setup.sh" || updated.Scripts.StepScript != "/absolute/step.sh" || updated.Scripts.TeardownScript != "" {
		t.Errorf("raw scripts = %+v", updated.Scripts)
	}
	text := string(mustRead(t, path))
	zetaBlock := configBlock(text, "zeta:")
	if !strings.Contains(zetaBlock, "setup_script: scripts/relative-setup.sh") || !strings.Contains(zetaBlock, "step_script: /absolute/step.sh") || strings.Contains(zetaBlock, "teardown_script:") {
		t.Errorf("scripts not written as raw values/omitted empty:\n%s", zetaBlock)
	}
}

func TestConfigStore_AtomicWrite(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	store := config.NewConfigStore(path)
	entry, _ := store.Get("alpha")
	if _, err := store.Update(app.ProjectCandidate{Name: "alpha", Path: "/updated"}, entry.Revision); err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
	tmp := filepath.Join(filepath.Dir(path), ".config.yaml.tmp")
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary file left behind: %v", err)
	}
}

func TestConfigStore_WriteDoesNotFollowTemporarySymlink(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "config.yaml")
	if err := os.WriteFile(path, []byte(storeFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(parent, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(parent, ".config.yaml.tmp")
	if err := os.Symlink(victim, tmp); err != nil {
		t.Fatal(err)
	}
	store := config.NewConfigStore(path)
	if _, err := store.Create(app.ProjectCandidate{Name: "new", Path: "/new"}); err == nil {
		t.Fatal("Create() error = nil with pre-existing temp symlink, want error")
	}
	if content := string(mustRead(t, victim)); content != "keep" {
		t.Errorf("victim content = %q, want keep", content)
	}
}

func TestConfigStore_InvalidCandidateNoWrite(t *testing.T) {
	path := writeStoreConfig(t, storeFixture, 0o600)
	before, _ := os.ReadFile(path)
	store := config.NewConfigStore(path)
	_, err := store.Create(app.ProjectCandidate{Name: "broken", Path: "relative/path"})
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Create(relative path) error = %v, want *app.ValidationError", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Error("invalid candidate changed the file")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func configBlock(text, key string) string {
	start := strings.Index(text, key)
	if start < 0 {
		return ""
	}
	rest := text[start:]
	// Stop at the next project key (two-space indented mapping entry).
	lines := strings.Split(rest, "\n")
	block := []string{lines[0]}
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.Contains(line, ":") {
			break
		}
		block = append(block, line)
	}
	return strings.Join(block, "\n")
}
