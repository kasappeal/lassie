package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
	"gopkg.in/yaml.v3"
)

var _ app.ProjectStore = ConfigStore{}

// ConfigStore is the file-truth store for project entries in one config.yaml.
// Saves edit only the projects.<name> YAML node and preserve comments,
// formatting, and every unrelated entry.
type ConfigStore struct {
	path string
}

// NewConfigStore returns a project store backed by the config.yaml at path.
func NewConfigStore(path string) ConfigStore {
	return ConfigStore{path: path}
}

// Catalog returns every project in config.yaml, sorted by name, using the raw
// values written in the file.
func (s ConfigStore) Catalog() ([]app.ProjectFileEntry, error) {
	raw, info, err := readConfigFile(s.path)
	if err != nil {
		return nil, err
	}
	root, err := parseDocumentRoot(raw)
	if err != nil {
		return nil, fmt.Errorf("decode config %q: %w", s.path, err)
	}
	_, projectsVal, _ := findMappingPair(root, "projects")
	if projectsVal == nil || projectsVal.Kind != yaml.MappingNode {
		return []app.ProjectFileEntry{}, nil
	}

	type pair struct {
		name string
		node *yaml.Node
	}
	pairs := make([]pair, 0, len(projectsVal.Content)/2)
	for i := 0; i+1 < len(projectsVal.Content); i += 2 {
		pairs = append(pairs, pair{name: projectsVal.Content[i].Value, node: projectsVal.Content[i+1]})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].name < pairs[j].name })

	revision := revisionOf(raw)
	modified := info.ModTime().UTC().Format(time.RFC3339)
	fullCfg, fullErr := parseConfigBytes(s.path, raw)
	projectFieldErrs := map[string][]domain.FieldError{}
	if fullErr == nil {
		for _, fieldErr := range fullCfg.ProjectFieldErrors() {
			for _, p := range pairs {
				if strings.HasPrefix(fieldErr.Field, "projects."+p.name+".") {
					projectFieldErrs[p.name] = append(projectFieldErrs[p.name], fieldErr)
					break
				}
			}
		}
	}

	entries := make([]app.ProjectFileEntry, 0, len(pairs))
	for _, p := range pairs {
		entry := app.ProjectFileEntry{
			Name:        p.name,
			Workflows:   []string{},
			Valid:       true,
			Diagnostics: []string{},
			Revision:    revision,
			Modified:    modified,
			ConfigPath:  s.path,
		}
		var project fileProject
		if decodeErr := p.node.Decode(&project); decodeErr != nil {
			entry.Valid = false
			entry.Diagnostics = append(entry.Diagnostics, decodeErr.Error())
		} else {
			entry.Path = project.Path
			entry.WorktreeMode = worktreeMode(project.Worktree)
			entry.Coordinator = project.Coordinator
			entry.Workflows = append(entry.Workflows, project.Workflows...)
			entry.Scripts = app.ProjectScripts{
				SetupScript:    project.SetupScript,
				StepScript:     project.StepScript,
				TeardownScript: project.TeardownScript,
			}
		}
		if fullErr != nil {
			entry.Valid = false
			entry.Diagnostics = append(entry.Diagnostics, fullErr.Error())
		} else if fieldErrs := projectFieldErrs[p.name]; len(fieldErrs) > 0 {
			entry.Valid = false
			for _, fieldErr := range fieldErrs {
				entry.Diagnostics = append(entry.Diagnostics, fieldErr.Message)
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Get returns one project entry; unknown names report app.ErrProjectNotFound.
func (s ConfigStore) Get(name string) (app.ProjectFileEntry, error) {
	entries, err := s.Catalog()
	if err != nil {
		return app.ProjectFileEntry{}, err
	}
	for _, entry := range entries {
		if entry.Name == name {
			return entry, nil
		}
	}
	return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, name)
}

// Create validates and atomically writes a new project entry. Duplicate names
// report app.ErrProjectExists.
func (s ConfigStore) Create(candidate app.ProjectCandidate) (app.ProjectFileEntry, error) {
	raw, info, err := readConfigFile(s.path)
	if err != nil {
		return app.ProjectFileEntry{}, err
	}
	root, err := parseDocumentRoot(raw)
	if err != nil {
		return app.ProjectFileEntry{}, fmt.Errorf("decode config %q: %w", s.path, err)
	}
	projectsKey, projectsVal, projectsKeyIndex := findMappingPair(root, "projects")
	if projectsVal != nil && projectsVal.Kind == yaml.MappingNode {
		if existing, _, _ := findMappingPair(projectsVal, candidate.Name); existing != nil {
			return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectExists, candidate.Name)
		}
	}

	mutated, err := spliceProject(raw, root, projectsKey, projectsVal, projectsKeyIndex, nil, nil, candidate, changeCreate)
	if err != nil {
		return app.ProjectFileEntry{}, err
	}
	if err := validateCandidateBytes(s.path, mutated); err != nil {
		return app.ProjectFileEntry{}, err
	}
	if err := writeAtomic(s.path, mutated, info.Mode().Perm()); err != nil {
		return app.ProjectFileEntry{}, err
	}
	return s.Get(candidate.Name)
}

// Update validates the candidate, checks revision, and atomically replaces the
// existing project entry in place. A revision mismatch leaves the file
// untouched.
func (s ConfigStore) Update(candidate app.ProjectCandidate, revision string) (app.ProjectFileEntry, error) {
	raw, info, err := readConfigFile(s.path)
	if err != nil {
		return app.ProjectFileEntry{}, err
	}
	if revisionOf(raw) != revision {
		return app.ProjectFileEntry{}, fmt.Errorf("project %q %w", candidate.Name, app.ErrProjectStale)
	}
	root, err := parseDocumentRoot(raw)
	if err != nil {
		return app.ProjectFileEntry{}, fmt.Errorf("decode config %q: %w", s.path, err)
	}
	projectsKey, projectsVal, projectsKeyIndex := findMappingPair(root, "projects")
	if projectsVal == nil || projectsVal.Kind != yaml.MappingNode {
		return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, candidate.Name)
	}
	keyNode, _, _ := findMappingPair(projectsVal, candidate.Name)
	if keyNode == nil {
		return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, candidate.Name)
	}

	mutated, err := spliceProject(raw, root, projectsKey, projectsVal, projectsKeyIndex, keyNode, projectsVal, candidate, changeUpdate)
	if err != nil {
		return app.ProjectFileEntry{}, err
	}
	if err := validateCandidateBytes(s.path, mutated); err != nil {
		return app.ProjectFileEntry{}, err
	}
	if err := writeAtomic(s.path, mutated, info.Mode().Perm()); err != nil {
		return app.ProjectFileEntry{}, err
	}
	return s.Get(candidate.Name)
}

// Delete removes only the projects.<name> mapping after checking revision. The
// last remaining project is rejected by validation; the file stays untouched.
func (s ConfigStore) Delete(name, revision string) error {
	raw, info, err := readConfigFile(s.path)
	if err != nil {
		return err
	}
	if revisionOf(raw) != revision {
		return fmt.Errorf("project %q %w", name, app.ErrProjectStale)
	}
	root, err := parseDocumentRoot(raw)
	if err != nil {
		return fmt.Errorf("decode config %q: %w", s.path, err)
	}
	projectsKey, projectsVal, projectsKeyIndex := findMappingPair(root, "projects")
	if projectsVal == nil || projectsVal.Kind != yaml.MappingNode {
		return fmt.Errorf("%w: %q", app.ErrProjectNotFound, name)
	}
	keyNode, _, _ := findMappingPair(projectsVal, name)
	if keyNode == nil {
		return fmt.Errorf("%w: %q", app.ErrProjectNotFound, name)
	}

	mutated, err := spliceProject(raw, root, projectsKey, projectsVal, projectsKeyIndex, keyNode, projectsVal, app.ProjectCandidate{}, changeDelete)
	if err != nil {
		return err
	}
	if err := validateCandidateBytes(s.path, mutated); err != nil {
		return err
	}
	return writeAtomic(s.path, mutated, info.Mode().Perm())
}

type changeKind int

const (
	changeCreate changeKind = iota
	changeUpdate
	changeDelete
)

type saveProject struct {
	Path           string   `yaml:"path"`
	Worktree       *bool    `yaml:"worktree,omitempty"`
	Coordinator    string   `yaml:"coordinator,omitempty"`
	Workflows      []string `yaml:"workflows,omitempty"`
	SetupScript    string   `yaml:"setup_script,omitempty"`
	StepScript     string   `yaml:"step_script,omitempty"`
	TeardownScript string   `yaml:"teardown_script,omitempty"`
}

func candidateSaveProject(candidate app.ProjectCandidate) saveProject {
	return saveProject{
		Path:           candidate.Path,
		Worktree:       candidate.Worktree,
		Coordinator:    candidate.Coordinator,
		Workflows:      candidate.Workflows,
		SetupScript:    candidate.SetupScript,
		StepScript:     candidate.StepScript,
		TeardownScript: candidate.TeardownScript,
	}
}

func spliceProject(raw []byte, root, projectsKey, projectsVal *yaml.Node, projectsKeyIndex int, targetKey, targetMapping *yaml.Node, candidate app.ProjectCandidate, kind changeKind) ([]byte, error) {
	lines, trailingNewline, crlf := splitRaw(raw)
	newlineSuffix := ""
	if crlf {
		newlineSuffix = "\r"
	}
	_ = newlineSuffix

	if projectsKey == nil || projectsVal == nil {
		if kind != changeCreate {
			return nil, fmt.Errorf("config has no projects mapping")
		}
		entryLines, err := encodeProjectEntry(candidate, 2, crlf)
		if err != nil {
			return nil, err
		}
		lines = append(lines, "projects:"+newlineSuffix)
		lines = append(lines, entryLines...)
		return joinRaw(lines, trailingNewline), nil
	}

	// An empty flow mapping ("projects: {}") is normalised to a block mapping
	// before inserting the first project.
	if projectsVal.Kind == yaml.MappingNode && projectsVal.Style&yaml.FlowStyle != 0 && len(projectsVal.Content) == 0 && kind == changeCreate {
		lineIndex := projectsKey.Line - 1
		if lineIndex >= 0 && lineIndex < len(lines) {
			lines[lineIndex] = strings.Replace(lines[lineIndex], "{}", "", 1)
		}
		projectsVal.Style &^= yaml.FlowStyle
		projectsVal.Kind = yaml.MappingNode
	}

	if projectsVal.Kind != yaml.MappingNode {
		if kind != changeCreate {
			return nil, fmt.Errorf("config projects entry is not a mapping")
		}
		entryLines, err := encodeProjectEntry(candidate, 2, crlf)
		if err != nil {
			return nil, err
		}
		insert := projectsKey.Line
		if insert > len(lines) {
			insert = len(lines)
		}
		lines = insertLines(lines, insert, entryLines)
		return joinRaw(lines, trailingNewline), nil
	}

	switch kind {
	case changeUpdate:
		if targetKey == nil {
			return nil, fmt.Errorf("%w: %q", app.ErrProjectNotFound, candidate.Name)
		}
		nextKey := nextSiblingKey(targetMapping, targetKey)
		fallback := nextTopLevelEnd(root, projectsKeyIndex, len(lines))
		start, end := entryRange(targetKey, nextKey, fallback, lines, false)
		indent := targetKey.Column - 1
		if indent < 0 {
			indent = 0
		}
		entryLines, err := encodeProjectEntry(candidate, indent, crlf)
		if err != nil {
			return nil, err
		}
		lines = spliceLines(lines, start, end, entryLines)
		return joinRaw(lines, trailingNewline), nil

	case changeDelete:
		if targetKey == nil {
			return nil, fmt.Errorf("%w: %q", app.ErrProjectNotFound, candidate.Name)
		}
		nextKey := nextSiblingKey(targetMapping, targetKey)
		fallback := nextTopLevelEnd(root, projectsKeyIndex, len(lines))
		start, end := entryRange(targetKey, nextKey, fallback, lines, true)
		lines = spliceLines(lines, start, end, nil)
		return joinRaw(lines, trailingNewline), nil

	case changeCreate:
		if len(projectsVal.Content) == 0 {
			indent := 2
			entryLines, err := encodeProjectEntry(candidate, indent, crlf)
			if err != nil {
				return nil, err
			}
			insert := projectsKey.Line
			if insert > len(lines) {
				insert = len(lines)
			}
			lines = insertLines(lines, insert, entryLines)
			return joinRaw(lines, trailingNewline), nil
		}
		lastKey := projectsVal.Content[len(projectsVal.Content)-2]
		fallback := nextTopLevelEnd(root, projectsKeyIndex, len(lines))
		_, end := entryRange(lastKey, nil, fallback, lines, false)
		indent := projectsVal.Content[0].Column - 1
		if indent < 0 {
			indent = 2
		}
		entryLines, err := encodeProjectEntry(candidate, indent, crlf)
		if err != nil {
			return nil, err
		}
		lines = insertLines(lines, end, entryLines)
		return joinRaw(lines, trailingNewline), nil
	}
	return nil, fmt.Errorf("unsupported project change")
}

func encodeProjectEntry(candidate app.ProjectCandidate, indent int, crlf bool) ([]string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]saveProject{candidate.Name: candidateSaveProject(candidate)}); err != nil {
		return nil, fmt.Errorf("marshal project %q: %w", candidate.Name, err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("marshal project %q: %w", candidate.Name, err)
	}
	text := strings.TrimSuffix(buf.String(), "\n")
	lines := strings.Split(text, "\n")
	prefix := strings.Repeat(" ", indent)
	for i := range lines {
		if lines[i] != "" {
			lines[i] = prefix + lines[i]
		}
		if crlf {
			lines[i] += "\r"
		}
	}
	return lines, nil
}

func parseDocumentRoot(raw []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, errors.New("empty YAML document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("config root must be a mapping")
	}
	return root, nil
}

func findMappingPair(mapping *yaml.Node, key string) (*yaml.Node, *yaml.Node, int) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, nil, -1
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i], mapping.Content[i+1], i
		}
	}
	return nil, nil, -1
}

func nextSiblingKey(mapping *yaml.Node, key *yaml.Node) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i] == key {
			if i+2 < len(mapping.Content) {
				return mapping.Content[i+2]
			}
			return nil
		}
	}
	return nil
}

func nextTopLevelEnd(root *yaml.Node, projectsKeyIndex, lineCount int) int {
	if root == nil || root.Kind != yaml.MappingNode || projectsKeyIndex < 0 {
		return lineCount
	}
	if projectsKeyIndex+2 < len(root.Content) {
		nextKey := root.Content[projectsKeyIndex+2]
		return blockStartLine(nextKey) - 1
	}
	return lineCount
}

func blockStartLine(node *yaml.Node) int {
	headLines := 0
	if node.HeadComment != "" {
		headLines = strings.Count(node.HeadComment, "\n") + 1
	}
	start := node.Line - headLines
	if start < 1 {
		start = 1
	}
	return start
}

func entryRange(key, nextKey *yaml.Node, fallbackEnd int, lines []string, includeHead bool) (int, int) {
	startLine := key.Line
	if includeHead {
		startLine = blockStartLine(key)
	}
	start := startLine - 1
	if start < 0 {
		start = 0
	}
	end := fallbackEnd
	if nextKey != nil {
		end = blockStartLine(nextKey) - 1
	}
	if end > len(lines) {
		end = len(lines)
	}
	if start > end {
		start = end
	}
	for end > start && isBlankLine(lines[end-1]) {
		end--
	}
	return start, end
}

func isBlankLine(line string) bool {
	return strings.TrimSpace(strings.TrimSuffix(line, "\r")) == ""
}

func splitRaw(raw []byte) ([]string, bool, bool) {
	s := string(raw)
	if s == "" {
		return nil, false, false
	}
	crlf := strings.Contains(s, "\r\n")
	trailing := strings.HasSuffix(s, "\n")
	if trailing {
		s = strings.TrimSuffix(s, "\n")
	}
	return strings.Split(s, "\n"), trailing, crlf
}

func joinRaw(lines []string, trailingNewline bool) []byte {
	text := strings.Join(lines, "\n")
	if trailingNewline {
		text += "\n"
	}
	return []byte(text)
}

func spliceLines(lines []string, start, end int, replacement []string) []string {
	result := make([]string, 0, len(lines)-(end-start)+len(replacement))
	result = append(result, lines[:start]...)
	result = append(result, replacement...)
	result = append(result, lines[end:]...)
	return result
}

func insertLines(lines []string, at int, inserted []string) []string {
	return spliceLines(lines, at, at, inserted)
}

func worktreeMode(worktree *bool) string {
	if worktree == nil {
		return "auto"
	}
	if *worktree {
		return "always"
	}
	return "never"
}

func readConfigFile(path string) ([]byte, os.FileInfo, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read config %q: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("stat config %q: %w", path, err)
	}
	return raw, info, nil
}

func validateCandidateBytes(path string, data []byte) error {
	if _, err := parseConfigBytes(path, data); err != nil {
		return &app.ValidationError{Fields: []domain.FieldError{{
			Field:   "projects",
			Message: err.Error(),
		}}}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmpPath := filepath.Join(dir, "."+filepath.Base(path)+".tmp")
	file, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("write temporary config %q: %w", tmpPath, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temporary config %q: %w", tmpPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temporary config %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace config %q: %w", path, err)
	}
	return nil
}

func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
