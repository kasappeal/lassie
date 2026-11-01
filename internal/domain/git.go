package domain

// GitInfo describes the committed state of a project's Git repository that a
// task run should be based on.
type GitInfo struct {
	CommitSHA string
	Branch    string
	Detached  bool
}
