package gitx_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jeremylongshore/code-intel/internal/gitx"
	"github.com/jeremylongshore/code-intel/internal/testhelper"
)

func TestScrubEnv(t *testing.T) {
	env := []string{"PATH=/bin", "GIT_DIR=/x/.git", "GIT_AUTHOR_NAME=kept", "GIT_INDEX_FILE=/x/.git/index",
		"GIT_CONFIG_GLOBAL=kept", "GIT_CONFIG=dropped", "GIT_DIRECTORY=kept", "HOME=/h", "GIT_PREFIX="}
	want := []string{"PATH=/bin", "GIT_AUTHOR_NAME=kept", "GIT_CONFIG_GLOBAL=kept", "GIT_DIRECTORY=kept", "HOME=/h"}
	if got := gitx.ScrubEnv(env); !reflect.DeepEqual(got, want) {
		t.Errorf("ScrubEnv = %v\nwant       %v", got, want)
	}
}

func open(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	repo, err := gitx.Open(dir, testhelper.Env(t))
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestOpenFromASubdirectoryAndAWorktree(t *testing.T) {
	dir := testhelper.Repo(t, map[string]string{"a/b/c.txt": "c\n"})
	repo := open(t, filepath.Join(dir, "a", "b"))
	if repo.Root != dir || repo.CommonDir != filepath.Join(dir, ".git") {
		t.Errorf("root %s, common dir %s; want %s", repo.Root, repo.CommonDir, dir)
	}
	if repo.Branch() != "main" {
		t.Errorf("branch = %s", repo.Branch())
	}
	hooks, err := repo.HooksDir()
	if err != nil || hooks != filepath.Join(dir, ".git", "hooks") {
		t.Errorf("hooks dir %s, %v", hooks, err)
	}

	// A linked worktree keeps its records in the shared git directory.
	linked := filepath.Join(testhelper.TempDir(t), "linked")
	testhelper.Git(t, dir, "worktree", "add", "-q", "-b", "side", linked)
	wt := open(t, linked)
	if wt.Root != linked || wt.CommonDir != filepath.Join(dir, ".git") || wt.Branch() != "side" {
		t.Errorf("worktree: root %s, common dir %s, branch %s", wt.Root, wt.CommonDir, wt.Branch())
	}

	if _, err := gitx.Open(t.TempDir(), testhelper.Env(t)); err == nil {
		t.Error("a directory outside any repository must be an error")
	}
	if _, err := repo.MergeBase("--output=x"); err == nil {
		t.Error("a ref that looks like an option must be refused")
	}
	if _, err := repo.MergeBase("no-such-ref"); err == nil {
		t.Error("a missing ref must be an error")
	}
}

func TestChangedFilesAndStage(t *testing.T) {
	dir := testhelper.Repo(t, map[string]string{
		"kept.txt": "kept\n", "edited.txt": "old\n", "deleted.txt": "x\n", "moved.txt": "moved content\n", ".gitignore": "ignored/\n",
	})
	repo := open(t, dir)
	base, err := repo.MergeBase("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	testhelper.Write(t, dir, map[string]string{"edited.txt": "new\n", "new dir/untracked ü.txt": "u\n", "ignored/x.txt": "i\n", "staged.txt": "s\n"})
	testhelper.Git(t, dir, "add", "staged.txt")
	testhelper.Git(t, dir, "rm", "-q", "deleted.txt")
	testhelper.Git(t, dir, "mv", "moved.txt", "renamed.txt")
	index, _ := os.ReadFile(filepath.Join(dir, ".git", "index"))

	snap, err := repo.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	files, err := snap.ChangedFiles(base)
	want := []string{"deleted.txt", "edited.txt", "moved.txt", "new dir/untracked ü.txt", "renamed.txt", "staged.txt"}
	if err != nil || !reflect.DeepEqual(files, want) {
		t.Errorf("changed files %q, %v\nwant          %q", files, err, want)
	}

	staged, err := snap.Stage(base)
	tree := staged.Tree
	if err != nil || len(tree) < 40 {
		t.Fatalf("tree id %q, %v", tree, err)
	}
	if !reflect.DeepEqual(staged.Files, want) || staged.Submodules {
		t.Errorf("staged files %q (submodules %v)\nwant         %q", staged.Files, staged.Submodules, want)
	}
	listing := testhelper.Git(t, dir, "ls-tree", "-r", "--name-only", "-z", tree)
	if !strings.Contains(listing, "untracked ü.txt") || strings.Contains(listing, "ignored/") || strings.Contains(listing, "deleted.txt") {
		t.Errorf("the tree must hold the working state, untracked files included and ignored ones not:\n%q", listing)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, ".git", "index")); string(after) != string(index) {
		t.Error("the real index was written")
	}

	// Same working state, same id; one more byte, another id.
	again, _ := repo.Snapshot()
	defer again.Close()
	if st, _ := again.Stage(base); st.Tree != tree {
		t.Errorf("tree id is not stable: %s then %s", tree, st.Tree)
	}
	testhelper.Write(t, dir, map[string]string{"new dir/untracked ü.txt": "u!\n"})
	third, _ := repo.Snapshot()
	defer third.Close()
	if st, _ := third.Stage(base); st.Tree == tree || st.Tree == "" {
		t.Errorf("tree id did not change with the content: %s", st.Tree)
	}

	if _, err := snap.ChangedFiles("no-such-commit"); err == nil {
		t.Error("a failing git diff must be returned as an error")
	}
}
