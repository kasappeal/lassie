package orca

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
)

func TestOrcaDirLinks(t *testing.T) {
	data := t.TempDir()
	executor := Executor{artifactsDir: filepath.Join(data, "artifacts")}
	newRun := func(id, title string) (domain.TaskRun, string) {
		run := domain.TaskRun{ID: id, Task: domain.Task{Title: title}}
		return run, filepath.Join(data, "worktrees", id)
	}

	first, firstDir := newRun("11111111-aaaa", "Fix: the Bug!")
	link := executor.orcaDir(first, firstDir, true)
	if want := filepath.Join(data, "orca", "🐶-fix-the-bug"); link != want {
		t.Fatalf("link = %q, want %q", link, want)
	}

	first.Task.Title = "A refined title"
	if again := executor.orcaDir(first, firstDir, true); again != link {
		t.Errorf("link after a title change = %q, want the stable %q", again, link)
	}

	second, secondDir := newRun("22222222-bbbb", "Fix the bug")
	if got, want := executor.orcaDir(second, secondDir, true), filepath.Join(data, "orca", "🐶-fix-the-bug-22222222"); got != want {
		t.Errorf("colliding link = %q, want %q", got, want)
	}

	project := filepath.Join(data, "project")
	if got := executor.orcaDir(first, project, true); got != project {
		t.Errorf("non-worktree dir = %q, want it unchanged", got)
	}

	if got := executor.orcaDir(domain.TaskRun{ID: "33333333"}, filepath.Join(data, "worktrees", "33333333"), false); got != filepath.Join(data, "worktrees", "33333333") {
		t.Errorf("no link and no create = %q, want the real directory", got)
	}

	executor.removeOrcaLink(first, firstDir)
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("link still exists after removeOrcaLink (err %v)", err)
	}
}
