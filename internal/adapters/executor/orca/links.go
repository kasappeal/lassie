package orca

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kasappeal/lassie/internal/domain"
)

// Orca names a folder workspace's project after the directory's last path
// segment, and run worktrees are named by run ID. So Orca addresses a run
// through a symlink named "🐶-<slug>" that points at the real run directory.
// The link is found again by reading the links, so no state is stored.

const maxSlugLength = 40

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

// linksDir holds the symlinks Orca registers, next to the worktrees.
func (e Executor) linksDir() string {
	return filepath.Join(filepath.Dir(e.artifactsDir), "orca")
}

// orcaDir returns the path Orca knows the run's directory by. Directories
// that are not Lassie run worktrees (a project path) are returned as is. The
// link is created when missing and create is set; when it cannot be created,
// the real directory is used, so the run still works with the long name.
func (e Executor) orcaDir(run domain.TaskRun, runDir string, create bool) string {
	if runDir == "" || filepath.Dir(runDir) != e.worktreesDir() {
		return runDir
	}
	dir := e.linksDir()
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			link := filepath.Join(dir, entry.Name())
			if target, err := os.Readlink(link); err == nil && target == runDir {
				return link
			}
		}
	}
	if !create || os.MkdirAll(dir, 0o755) != nil {
		return runDir
	}
	name := "🐶-" + slugify(runTitle(run), run.ID)
	link := filepath.Join(dir, name)
	if _, err := os.Lstat(link); err == nil {
		// Another run already took this name; the run ID keeps it unique.
		link = filepath.Join(dir, name+"-"+shortID(run.ID))
	}
	if os.Symlink(runDir, link) != nil {
		return runDir
	}
	return link
}

// removeOrcaLink deletes the run's link once its workspace is closed.
func (e Executor) removeOrcaLink(run domain.TaskRun, runDir string) {
	if link := e.orcaDir(run, runDir, false); link != runDir {
		_ = os.Remove(link)
	}
}

// slugify makes a short, lowercase, dash-separated name from a title, falling
// back to the given value when nothing usable is left.
func slugify(title, fallback string) string {
	slug := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > maxSlugLength {
		slug = strings.Trim(slug[:maxSlugLength], "-")
	}
	if slug == "" {
		return fallback
	}
	return slug
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
