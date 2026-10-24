package dvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRunner records the commands and fails the one named in fail.
type fakeRunner struct {
	calls []string
	fail  string
}

// Run records args and fails when the command is fail.
func (f *fakeRunner) Run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if args[0] == f.fail {
		return "", errors.New("dvc " + args[0] + " failed")
	}
	return "", nil
}

// pointer writes a .dvc file for data/external/guardian under a temporary repository.
func pointer(t *testing.T, md5 string) string {
	t.Helper()
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "data", "external"), 0o755)
	body := "outs:\n- md5: " + md5 + "\n  size: 1\n  nfiles: 1\n  hash: md5\n  path: guardian\n"
	os.WriteFile(filepath.Join(repo, "data", "external", "guardian.dvc"), []byte(body), 0o644)
	return repo
}

// TestCommitAddsThenPushesAndReturnsTheVersion: add before push, both on the corpus folder only.
func TestCommitAddsThenPushesAndReturnsTheVersion(t *testing.T) {
	f := &fakeRunner{}
	c := NewCorpus(f, pointer(t, "abc.dir"), "data/external/guardian")
	version, err := c.Commit(context.Background())
	if err != nil || version != "abc.dir" || strings.Join(f.calls, ";") != "add data/external/guardian;push data/external/guardian" {
		t.Fatalf("version %q err %v calls %v", version, err, f.calls)
	}
}

// TestFailedAddStopsBeforePush: nothing is pushed when add fails.
func TestFailedAddStopsBeforePush(t *testing.T) {
	f := &fakeRunner{fail: "add"}
	if _, err := NewCorpus(f, pointer(t, "x"), "data/external/guardian").Commit(context.Background()); err == nil || len(f.calls) != 1 {
		t.Fatalf("err %v calls %v", err, f.calls)
	}
}

// TestPullAsksForTheCorpusOnly: pull names the corpus folder.
func TestPullAsksForTheCorpusOnly(t *testing.T) {
	f := &fakeRunner{}
	NewCorpus(f, t.TempDir(), "data/external/guardian").Pull(context.Background())
	if strings.Join(f.calls, ";") != "pull data/external/guardian" {
		t.Fatal(f.calls)
	}
}

// TestCLIReportsTheTailOfAFailure: a failing program gives an error with its last output lines.
func TestCLIReportsTheTailOfAFailure(t *testing.T) {
	c := &CLI{repo: t.TempDir(), bin: "sh"}
	_, err := c.Run(context.Background(), "-c", "echo one; echo two; echo three; echo four; exit 3")
	if err == nil || !strings.HasSuffix(err.Error(), "exit status 3: two | three | four") {
		t.Fatalf("err %v", err)
	}
	if out, err := c.Run(context.Background(), "-c", "echo ok"); err != nil || out != "ok\n" {
		t.Fatalf("%q %v", out, err)
	}
}
