//go:build integration

package dvc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// dvcRepo makes a repository without git (dvc init --no-scm) with a local folder as default remote;
// skips when dvc is not on PATH (make test-integration puts the project .venv first).
func dvcRepo(t *testing.T) (string, *CLI) {
	t.Helper()
	if _, err := exec.LookPath("dvc"); err != nil {
		t.Skip("dvc not on PATH")
	}
	repo, remote := t.TempDir(), t.TempDir()
	cli := NewCLI(repo)
	for _, args := range [][]string{{"init", "--no-scm"}, {"remote", "add", "-d", "local", remote}} {
		if out, err := cli.Run(context.Background(), args...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return repo, cli
}

// TestCommitThenPullRestoresTheCorpus: add and push a two-file corpus, delete it with the cache, pull
// it back; the version is the md5 dvc wrote into the pointer.
func TestCommitThenPullRestoresTheCorpus(t *testing.T) {
	repo, cli := dvcRepo(t)
	corpus := filepath.Join(repo, "data", "external", "guardian")
	os.MkdirAll(filepath.Join(corpus, "date=2026-07-01"), 0o755)
	os.WriteFile(filepath.Join(corpus, "date=2026-07-01", "page-1.json"), []byte(`{"response":{}}`), 0o644)
	os.WriteFile(filepath.Join(corpus, "_corpus.json"), []byte(`{"days":1}`), 0o644)
	c := NewCorpus(cli, repo, "data/external/guardian")
	version, err := c.Commit(context.Background())
	if err != nil || len(version) < 36 {
		t.Fatalf("version %q: %v", version, err)
	}
	os.RemoveAll(corpus)
	os.RemoveAll(filepath.Join(repo, ".dvc", "cache"))
	if err := c.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(corpus, "_corpus.json")); err != nil || string(data) != `{"days":1}` {
		t.Fatalf("%q %v", data, err)
	}
}
