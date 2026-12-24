package affinity

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// within fails the test when f is still running after a few seconds: opening a FIFO waits for a
// writer for ever.
func within[T any](t *testing.T, f func() T) T {
	t.Helper()
	got := make(chan T, 1)
	go func() { got <- f() }()
	select {
	case v := <-got:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("blocked: still reading after 3 s")
		panic("unreachable")
	}
}

func (tr *tree) fifo(parts ...string) string {
	tr.t.Helper()
	p := tr.path(parts...)
	os.Remove(p)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		tr.t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		tr.t.Skip("no FIFOs here:", err)
	}
	return p
}

func TestAFifoWhereGitKeepsAFileDoesNotBlock(t *testing.T) {
	for _, name := range []string{"commondir", "gitdir"} {
		tr := newTree(t)
		repo := tr.repo("shop")
		wt := tr.worktree(repo, "linked", "x")
		tr.fifo("shop", ".git", "worktrees", "x", name)
		within(t, func() Place { return NewRepos(time.Now).Of(EncodePath(wt)) })
	}
	tr := newTree(t)
	pipe := tr.fifo("pipe")
	if got := within(t, func() string { s, _ := readSmall(pipe, 0); return s }); got != "" {
		t.Fatalf("read %q from a FIFO", got)
	}
	// and one on the way to a folder a client names: it is not a directory to list
	got := within(t, func() Place { return NewRepos(time.Now).Of(EncodePath(tr.path("pipe", "below"))) })
	if got.Path != "" {
		t.Fatalf("%+v", got)
	}
}

// A folder's content is whoever made the folder's to choose. It joins a repository only when the
// repository names it back.
func TestAFolderThatTheRepositoryDoesNotNameIsNotItsWorktree(t *testing.T) {
	tr := newTree(t)
	shop := tr.repo("shop")
	real := tr.worktree(shop, "work", "real")
	gitdir := filepath.Join(shop, ".git", "worktrees", "real")

	// a copy of a worktree's .git file
	tr.file("gitdir: "+gitdir+"\n", "claims", ".git")
	// a link to it
	tr.dir("links")
	if err := os.Symlink(filepath.Join(real, ".git"), tr.path("links", ".git")); err != nil {
		t.Fatal(err)
	}
	// a git directory of its own that points back and names the shop as its common directory
	own := tr.path("forged", "store", "worktrees", "f")
	tr.file(filepath.Join(shop, ".git")+"\n", "forged", "store", "worktrees", "f", "commondir")
	tr.file(tr.path("forged", ".git")+"\n", "forged", "store", "worktrees", "f", "gitdir")
	tr.file("gitdir: "+own+"\n", "forged", ".git")

	r := NewRepos(time.Now)
	for _, name := range []string{"claims", "links", "forged"} {
		key := EncodePath(tr.path(name))
		if got := r.Of(key); got.Project != key || got.Worktree {
			t.Errorf("%s joined %+v", name, got)
		}
	}
	if got := r.Of(EncodePath(real)); got.Project != EncodePath(shop) || !got.Worktree {
		t.Errorf("the real worktree: %+v", got)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// What git itself writes must keep joining: these are the worktrees in real use.
func TestWorktreesMadeByGitJoinTheirRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	repo := path("work", "shop")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	git(t, repo, "worktree", "add", "-q", "--detach", path("work", "shop-work", "sibling"))
	git(t, repo, "worktree", "add", "-q", "--detach", path("work", "shop", ".claude", "worktrees", "inside"))
	worktrees := []string{path("work", "shop-work", "sibling"), path("work", "shop", ".claude", "worktrees", "inside")}
	// a path through a linked folder, as under a linked volume or /tmp
	if err := os.Symlink(path("work", "shop-work"), path("alias")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "worktree", "add", "-q", "--detach", path("alias", "through-link"))
	worktrees = append(worktrees, path("alias", "through-link"), path("work", "shop-work", "through-link"), path("alias", "sibling"))
	// moved by hand and repaired
	git(t, repo, "worktree", "add", "-q", "--detach", path("work", "before"))
	if err := os.Rename(path("work", "before"), path("work", "after")); err != nil {
		t.Fatal(err)
	}
	git(t, path("work", "after"), "worktree", "repair")
	worktrees = append(worktrees, path("work", "after"))

	r := NewRepos(time.Now)
	for _, dir := range worktrees {
		if got := r.Of(EncodePath(dir)); got.Project != EncodePath(repo) || !got.Worktree {
			t.Errorf("%s: %+v", dir, got)
		}
	}

	bare := path("bare.git")
	git(t, root, "clone", "-q", "--bare", repo, bare)
	git(t, bare, "worktree", "add", "-q", "--detach", path("of-bare"))
	if got := r.Of(EncodePath(path("of-bare"))); got.Project != EncodePath(bare) || !got.Worktree {
		t.Errorf("a worktree of a bare repository: %+v", got)
	}

	// relative links (git 2.48 and later)
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "-q", "--detach", "--relative-paths", path("work", "relative"))
	if cmd.Run() == nil {
		if got := r.Of(EncodePath(path("work", "relative"))); got.Project != EncodePath(repo) || !got.Worktree {
			t.Errorf("a worktree with relative links: %+v", got)
		}
	} else {
		t.Log("this git has no --relative-paths")
	}
}
