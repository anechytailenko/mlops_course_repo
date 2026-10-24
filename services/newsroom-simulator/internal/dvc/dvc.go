// Package dvc runs the DVC command line for the corpus (design 5.2): pull the corpus when the
// container starts without it, then add and push it after an update. DVC is a Python tool, so it is
// called as a program; credentials reach it as AWS_* in the environment and are never in arguments.
package dvc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Runner runs one dvc command in the repository and returns its combined output; a fake in tests.
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// CLI runs the dvc program in repo (the folder with .dvc).
type CLI struct {
	repo string
	bin  string
}

// NewCLI returns a runner of dvc in repo.
func NewCLI(repo string) *CLI {
	return &CLI{repo: repo, bin: "dvc"}
}

// Run starts dvc with args in the repository; a failure carries the last lines of the output.
func (c *CLI) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Dir = c.repo
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("dvc %s: %w: %s", strings.Join(args, " "), err, tail(out.String(), 3))
	}
	return out.String(), nil
}

// tail returns the last n non-empty lines of text, joined by " | ".
func tail(text string, n int) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], " | ")
}

// Corpus is the DVC-tracked corpus folder, relative to the repository.
type Corpus struct {
	runner Runner
	repo   string
	target string
}

// NewCorpus returns the corpus target (such as data/external/guardian) of the repository repo.
func NewCorpus(runner Runner, repo, target string) *Corpus {
	return &Corpus{runner: runner, repo: repo, target: target}
}

// Pull restores the corpus from the remote.
func (c *Corpus) Pull(ctx context.Context) error {
	_, err := c.runner.Run(ctx, "pull", c.target)
	return err
}

// Commit records the corpus as it is now (dvc add rewrites the .dvc pointer) and uploads the new
// objects to the remote; returns the md5 of the new version.
func (c *Corpus) Commit(ctx context.Context) (string, error) {
	if _, err := c.runner.Run(ctx, "add", c.target); err != nil {
		return "", err
	}
	if _, err := c.runner.Run(ctx, "push", c.target); err != nil {
		return "", err
	}
	return c.Version()
}

// Version returns the md5 recorded in the .dvc pointer of the corpus, the data version.
func (c *Corpus) Version() (string, error) {
	data, err := os.ReadFile(filepath.Join(c.repo, c.target+".dvc"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "- md5: "); ok {
			return value, nil
		}
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "md5: "); ok {
			return value, nil
		}
	}
	return "", fmt.Errorf("no md5 in %s.dvc", c.target)
}
